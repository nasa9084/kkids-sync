package mcpserver

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/nasa9084/kkids-sync/internal/store"
)

type bearer struct {
	token string
	base  http.RoundTripper
}

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return b.base.RoundTrip(r)
}

func setup(t *testing.T) (*httptest.Server, string, string) {
	t.Helper()
	ctx := context.Background()
	db, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	sis, _ := db.AddMember(ctx, store.Member{Name: "妹", Email: "sis@example.com", Role: store.RoleFamily, KidsProfileID: "P2"})
	mom, _ := db.AddMember(ctx, store.Member{Name: "母", Email: "mom@example.com", Role: store.RoleFamily, KidsProfileID: "P1"})
	if _, err := db.ApplySnapshot(ctx, store.LibrarySnapshot{
		Books: []store.Book{
			{ASIN: "B000000001", Title: "港町ミステリー 1"},
			{ASIN: "B000000002", Title: "港町ミステリー 2"},
			{ASIN: "B000000003", Title: "ひみつの本"},
		},
		Shared:   map[string][]string{"P2": {"B000000001"}},
		Complete: true,
	}); err != nil {
		t.Fatal(err)
	}
	for _, a := range []string{"B000000001", "B000000002"} {
		db.SetVisibility(ctx, a, true)
	}
	db.Select(ctx, sis.ID, "B000000001", "B000000002")
	db.Select(ctx, mom.ID, "B000000002")
	sisToken, _ := db.IssueToken(ctx, sis.ID, "muse")
	momToken, _ := db.IssueToken(ctx, mom.ID, "")
	srv := httptest.NewServer(Handler(db, slog.New(slog.NewTextHandler(io.Discard, nil))))
	t.Cleanup(srv.Close)
	return srv, sisToken, momToken
}

func connect(t *testing.T, url, token string) *mcp.ClientSession {
	t.Helper()
	c := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil)
	cs, err := c.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint:   url,
		HTTPClient: &http.Client{Transport: bearer{token, http.DefaultTransport}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

func call(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any, out any) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if res.IsError {
		t.Fatalf("%s: tool error %v", name, res.Content)
	}
	b, _ := json.Marshal(res.StructuredContent)
	if err := json.Unmarshal(b, out); err != nil {
		t.Fatal(err)
	}
}

func TestTools(t *testing.T) {
	srv, sisToken, momToken := setup(t)
	cs := connect(t, srv.URL, sisToken)

	tools, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range tools.Tools {
		names = append(names, tl.Name)
		if tl.Annotations == nil || !tl.Annotations.ReadOnlyHint {
			t.Errorf("%s is not marked read-only", tl.Name)
		}
	}
	if strings.Join(names, ",") != "get_series,list_series,list_shelf,search_books" {
		t.Errorf("tools: %v", names)
	}

	var shelf shelfOut
	call(t, cs, "list_shelf", nil, &shelf)
	if shelf.Total != 2 || shelf.Waiting != 1 || len(shelf.Books) != 2 {
		t.Fatalf("shelf: %+v", shelf)
	}
	for _, b := range shelf.Books {
		if b.Delivered != (b.ASIN == "B000000001") || b.AddedAt == "" || b.Volume == 0 {
			t.Errorf("book: %+v", b)
		}
	}

	var found booksOut
	call(t, cs, "search_books", map[string]any{"query": "本"}, &found)
	if len(found.Books) != 0 {
		t.Errorf("hidden book found: %+v", found)
	}
	call(t, cs, "search_books", map[string]any{"query": "港町"}, &found)
	if len(found.Books) != 2 {
		t.Errorf("search: %+v", found)
	}

	var list seriesListOut
	call(t, cs, "list_series", nil, &list)
	if len(list.Series) != 1 || list.Series[0].OnShelf != 2 {
		t.Fatalf("series list: %+v", list)
	}
	var vols seriesOut
	call(t, cs, "get_series", map[string]any{"series_id": list.Series[0].ID}, &vols)
	if len(vols.Books) != 2 || vols.Books[0].Volume != 1 {
		t.Errorf("series: %+v", vols)
	}

	// Mom's token sees mom's shelf only.
	var momShelf shelfOut
	call(t, connect(t, srv.URL, momToken), "list_shelf", nil, &momShelf)
	if momShelf.Total != 1 || momShelf.Books[0].ASIN != "B000000002" {
		t.Errorf("mom's shelf: %+v", momShelf)
	}
}

func TestAuth(t *testing.T) {
	srv, _, _ := setup(t)
	for _, token := range []string{"", "hnd_nope"} {
		req, _ := http.NewRequest("POST", srv.URL, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("token %q: %d", token, resp.StatusCode)
		}
	}
}
