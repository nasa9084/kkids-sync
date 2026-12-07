// Command kkids-sync-web serves ほんだな, the page family members use to pick
// the books shared with their Amazon Kids profiles, and owns the database.
//
//	kkids-sync-web serve                        run the web server
//	kkids-sync-web member add -name … -email …  register someone who may sign in
//	kkids-sync-web member list
//	kkids-sync-web bootstrap                    copy today's share state into selections (first run only)
//	kkids-sync-web token issue -member-id N [-label …]  let a family member's AI agent read their shelf (/mcp)
//	kkids-sync-web token list
//	kkids-sync-web token revoke -id N
//
// Configuration comes from the environment:
//
//	KKIDS_DB                  SQLite file (default kkids-sync.db)
//	KKIDS_LISTEN              address for family and admin pages (default :8080)
//	KKIDS_INTERNAL_LISTEN     address for the reconciler's internal API (default :8081)
//	KKIDS_INTERNAL_TOKEN      bearer token the reconciler must send; the internal API is off without it
//	KKIDS_ACCESS_TEAM_DOMAIN  Cloudflare Access team domain, e.g. example.cloudflareaccess.com
//	KKIDS_ACCESS_AUD          Access application audience tag
//	KKIDS_COVER_DIR           where book covers are cached (default covers)
//	KKIDS_DEV_EMAIL           skip Access and act as this address (local development only;
//	                          the server then listens on 127.0.0.1 only)
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/nasa9084/kkids-sync/internal/auth"
	"github.com/nasa9084/kkids-sync/internal/internalapi"
	"github.com/nasa9084/kkids-sync/internal/mcpserver"
	"github.com/nasa9084/kkids-sync/internal/store"
	"github.com/nasa9084/kkids-sync/internal/webui"
)

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := run(log, os.Args[1:], os.Stdout); err != nil {
		log.Error("failed", "err", err)
		os.Exit(1)
	}
}

func usage() error {
	return errors.New("usage: kkids-sync-web serve | member add -name NAME -email EMAIL [-role family|admin] [-kids-profile-name NAME | -kids-profile ID] | member list | bootstrap | token issue -member-id N [-label LABEL] | token list | token revoke -id N")
}

func run(log *slog.Logger, args []string, out io.Writer) error {
	if len(args) == 0 {
		return usage()
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	db, err := store.Open(ctx, envOr("KKIDS_DB", "kkids-sync.db"))
	if err != nil {
		return err
	}
	defer db.Close()

	switch args[0] {
	case "serve":
		return serve(ctx, log, db)
	case "bootstrap":
		n, err := db.BootstrapFromShared(ctx)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "selected %d shared books for their members and made them visible\n", n)
		return nil
	case "token":
		if len(args) < 2 {
			return usage()
		}
		switch args[1] {
		case "issue":
			return tokenIssue(ctx, db, args[2:], out)
		case "list":
			return tokenList(ctx, db, out)
		case "revoke":
			return tokenRevoke(ctx, db, args[2:], out)
		}
	case "member":
		if len(args) < 2 {
			return usage()
		}
		switch args[1] {
		case "add":
			return memberAdd(ctx, db, args[2:], out)
		case "list":
			return memberList(ctx, db, out)
		case "edit":
			return memberEdit(ctx, db, args[2:], out)
		}
	}
	return usage()
}

func serve(ctx context.Context, log *slog.Logger, db *store.Store) error {
	listen := envOr("KKIDS_LISTEN", ":8080")
	var verifier auth.EmailVerifier
	if dev := os.Getenv("KKIDS_DEV_EMAIL"); dev != "" {
		host, port, err := net.SplitHostPort(listen)
		if err != nil {
			return err
		}
		if host != "127.0.0.1" && host != "localhost" {
			listen = net.JoinHostPort("127.0.0.1", port)
		}
		log.Warn("development mode: Cloudflare Access is not checked", "as", dev, "listen", listen)
		verifier = auth.FixedEmail(dev)
	} else {
		v, err := auth.NewAccessVerifier(ctx, os.Getenv("KKIDS_ACCESS_TEAM_DOMAIN"), os.Getenv("KKIDS_ACCESS_AUD"))
		if err != nil {
			return fmt.Errorf("%w (set KKIDS_ACCESS_TEAM_DOMAIN and KKIDS_ACCESS_AUD, or KKIDS_DEV_EMAIL for local use)", err)
		}
		verifier = v
	}

	mux := http.NewServeMux()
	// Probes come from the kubelet, not through Access.
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		if err := db.Ping(r.Context()); err != nil {
			http.Error(w, "db unavailable", http.StatusServiceUnavailable)
			return
		}
		io.WriteString(w, "ok\n")
	})

	mux.Handle("GET /static/", webui.StaticHandler())

	// A family member's own AI agent reads their shelf here with a token
	// (token issue). It does not come through Cloudflare Access, which lets
	// /mcp by; the token is checked on every request.
	mcpserver.Version = webui.Version
	mux.Handle("/mcp", mcpserver.Handler(db, log))

	ui, err := webui.New(db, envOr("KKIDS_COVER_DIR", "covers"), log)
	if err != nil {
		return err
	}
	app := http.NewServeMux()
	ui.Routes(app)
	ui.AdminRoutes(app, db)
	mux.Handle("/", auth.Middleware(verifier, db, log)(app))

	servers := []*http.Server{{
		Addr:              listen,
		Handler:           webui.SecurityHeaders(mux),
		ReadHeaderTimeout: 10 * time.Second,
	}}
	if token := os.Getenv("KKIDS_INTERNAL_TOKEN"); token != "" {
		servers = append(servers, &http.Server{
			Addr:              envOr("KKIDS_INTERNAL_LISTEN", ":8081"),
			Handler:           internalapi.Handler(db, token, log),
			ReadHeaderTimeout: 10 * time.Second,
		})
	} else {
		log.Warn("KKIDS_INTERNAL_TOKEN is not set: the reconciler's internal API is off")
	}

	errc := make(chan error, len(servers))
	for _, srv := range servers {
		go func() { errc <- srv.ListenAndServe() }()
		log.Info("listening", "addr", srv.Addr)
	}
	err = nil
	select {
	case err = <-errc:
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, srv := range servers {
		err = errors.Join(err, srv.Shutdown(shutdown))
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func memberAdd(ctx context.Context, db *store.Store, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("member add", flag.ContinueOnError)
	name := fs.String("name", "", "display name")
	email := fs.String("email", "", "address used to sign in through Cloudflare Access")
	role := fs.String("role", string(store.RoleFamily), "family or admin")
	profile := fs.String("kids-profile", "", "Amazon Kids profile ID (amzn1.account.…), family only")
	profileName := fs.String("kids-profile-name", "", "Amazon Kids profile name as shown on the parent dashboard (e.g. りか); the reconciler finds the ID")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *name == "" || *email == "" {
		return errors.New("-name and -email are required")
	}
	if store.Role(*role) == store.RoleFamily && *profile == "" && *profileName == "" {
		return errors.New("family members need -kids-profile-name (or -kids-profile)")
	}
	m, err := db.AddMember(ctx, store.Member{Name: *name, Email: *email, Role: store.Role(*role), KidsProfileID: *profile, KidsProfileName: *profileName})
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "added %s (%s) as %s, id %d\n", m.Name, m.Email, m.Role, m.ID)
	return nil
}

func memberEdit(ctx context.Context, db *store.Store, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("member edit", flag.ContinueOnError)
	id := fs.Int64("id", 0, "member ID from member list (required)")
	name := fs.String("name", "", "new display name")
	email := fs.String("email", "", "new sign-in address")
	role := fs.String("role", "", "family or admin")
	profile := fs.String("kids-profile", "", `Amazon Kids profile ID; "" clears it`)
	profileName := fs.String("kids-profile-name", "", `Amazon Kids profile name; "" clears it`)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *id == 0 {
		return errors.New("-id is required (see member list)")
	}
	m, err := db.MemberByID(ctx, *id)
	if err != nil {
		return fmt.Errorf("member %d: %w", *id, err)
	}
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "name":
			m.Name = *name
		case "email":
			m.Email = *email
		case "role":
			m.Role = store.Role(*role)
		case "kids-profile":
			m.KidsProfileID = *profile
		case "kids-profile-name":
			m.KidsProfileName = *profileName
			if !isSet(fs, "kids-profile") {
				m.KidsProfileID = "" // relink by the new name
			}
		}
	})
	if m.Name == "" || m.Email == "" {
		return errors.New("name and email cannot be empty")
	}
	if err := db.UpdateMember(ctx, m); err != nil {
		return err
	}
	fmt.Fprintf(out, "updated %d: %s (%s) as %s\n", m.ID, m.Name, m.Email, m.Role)
	return nil
}

func isSet(fs *flag.FlagSet, name string) bool {
	set := false
	fs.Visit(func(f *flag.Flag) { set = set || f.Name == name })
	return set
}

func memberList(ctx context.Context, db *store.Store, out io.Writer) error {
	ms, err := db.Members(ctx)
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tNAME\tEMAIL\tROLE\tPROFILE NAME\tPROFILE ID")
	for _, m := range ms {
		id := m.KidsProfileID
		if id == "" && m.KidsProfileName != "" {
			id = "(not linked yet)"
		}
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\n", m.ID, m.Name, m.Email, m.Role, m.KidsProfileName, id)
	}
	return tw.Flush()
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func tokenIssue(ctx context.Context, db *store.Store, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("token issue", flag.ContinueOnError)
	id := fs.Int64("member-id", 0, "family member ID from member list (required)")
	label := fs.String("label", "", "what the token is for, e.g. muse")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *id == 0 {
		return errors.New("-member-id is required (see member list)")
	}
	raw, err := db.IssueToken(ctx, *id, *label)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "token (shown only now; give it to the agent as \"Authorization: Bearer <token>\"):\n%s\n", raw)
	return nil
}

func tokenList(ctx context.Context, db *store.Store, out io.Writer) error {
	ts, err := db.Tokens(ctx)
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tMEMBER\tLABEL\tCREATED\tLAST USED")
	for _, t := range ts {
		used := "never"
		if !t.LastUsedAt.IsZero() {
			used = t.LastUsedAt.Local().Format("2006-01-02 15:04")
		}
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\n", t.ID, t.MemberName, t.Label, t.CreatedAt.Local().Format("2006-01-02 15:04"), used)
	}
	return tw.Flush()
}

func tokenRevoke(ctx context.Context, db *store.Store, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("token revoke", flag.ContinueOnError)
	id := fs.Int64("id", 0, "token ID from token list (required)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *id == 0 {
		return errors.New("-id is required (see token list)")
	}
	if err := db.RevokeToken(ctx, *id); err != nil {
		return err
	}
	fmt.Fprintf(out, "revoked token %d\n", *id)
	return nil
}
