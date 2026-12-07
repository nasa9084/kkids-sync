// Package mcpserver lets a family member's own AI agent (Meta's Muse, for
// example) read their ほんだな shelf over MCP. It only reads: nothing here
// changes a shelf, so nothing reaches Amazon. Each request carries a
// member's token (see store.IssueToken) and sees exactly what that member
// sees on their own pages.
package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/nasa9084/kkids-sync/internal/store"
)

// Store is what the tools need from the database.
type Store interface {
	MemberByToken(ctx context.Context, raw string) (store.Member, error)
	SearchBooks(ctx context.Context, memberID int64, query string, limit, offset int) ([]store.BookView, error)
	SeriesBooks(ctx context.Context, memberID, seriesID int64) ([]store.BookView, error)
	ShelfBooks(ctx context.Context, memberID int64, limit, offset int) ([]store.BookView, error)
	ShelfCounts(ctx context.Context, memberID int64) (total, pending int, err error)
	FamilySeries(ctx context.Context, memberID int64, query string, byNew bool, limit, offset int) ([]store.SeriesView, error)
}

// Version is reported to clients.
var Version = "dev"

const pageSize = 100

const instructions = `ほんだな is a family bookshelf. The owner shares Kindle books with this
reader through an Amazon Kids profile; the reader picks the books they want
on their "shelf" and those are delivered to their Kindle.

These tools only read. They show the books this reader may see, which of
them are on their shelf, and whether each shelf book has reached their
Kindle yet ("delivered"). Read/unread status is not kept here: keep it
yourself, keyed by asin, which never changes.`

// Handler serves MCP over streamable HTTP. Requests need
// "Authorization: Bearer <token>".
func Handler(db Store, log *slog.Logger) http.Handler {
	srv := newServer(db)
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{
		Stateless:    true, // nothing to keep between calls
		JSONResponse: true,
		Logger:       log,
	})
	verify := func(ctx context.Context, token string, _ *http.Request) (*auth.TokenInfo, error) {
		m, err := db.MemberByToken(ctx, token)
		if errors.Is(err, store.ErrNotFound) {
			log.Warn("mcp: unknown token")
			return nil, auth.ErrInvalidToken
		}
		if err != nil {
			return nil, err
		}
		return &auth.TokenInfo{
			UserID:     strconv.FormatInt(m.ID, 10),
			Expiration: time.Now().Add(time.Hour), // the SDK requires one; tokens are checked on every request
		}, nil
	}
	return auth.RequireBearerToken(verify, nil)(h)
}

func memberID(req *mcp.CallToolRequest) (int64, error) {
	if req.Extra == nil || req.Extra.TokenInfo == nil {
		return 0, errors.New("not signed in")
	}
	return strconv.ParseInt(req.Extra.TokenInfo.UserID, 10, 64)
}

// Book is a book as the tools report it.
type Book struct {
	ASIN     string `json:"asin" jsonschema:"Amazon's ID for the book; stable, use it as the key"`
	Title    string `json:"title"`
	Series   string `json:"series,omitempty" jsonschema:"series name, if the book belongs to one"`
	SeriesID int64  `json:"series_id,omitempty" jsonschema:"for get_series"`
	Volume   int    `json:"volume,omitempty" jsonschema:"volume number within the series, when known"`
	OnShelf  bool   `json:"on_shelf" jsonschema:"the reader put it on their shelf"`
	// Delivered means Amazon shares it with the reader's Kindle already.
	Delivered bool   `json:"delivered" jsonschema:"on the shelf and already on the reader's Kindle"`
	AddedAt   string `json:"added_at,omitempty" jsonschema:"when it was put on the shelf (RFC 3339)"`
}

func toBook(b store.BookView) Book {
	out := Book{ASIN: b.ASIN, Title: b.Title, Series: b.SeriesName, SeriesID: b.SeriesID, OnShelf: b.OnShelf, Delivered: b.OnShelf && b.Shared}
	if b.SeriesID != 0 && b.SeriesIndex > 0 {
		out.Volume = b.SeriesIndex
	}
	if !b.SelectedAt.IsZero() {
		out.AddedAt = b.SelectedAt.UTC().Format(time.RFC3339)
	}
	return out
}

func toBooks(bs []store.BookView) []Book {
	out := make([]Book, 0, len(bs))
	for _, b := range bs {
		out = append(out, toBook(b))
	}
	return out
}

// Page holds a page number; pages start at 0.
type Page struct {
	Page int `json:"page,omitempty" jsonschema:"page number, from 0"`
}

type shelfOut struct {
	Total    int    `json:"total" jsonschema:"books on the shelf"`
	Waiting  int    `json:"waiting" jsonschema:"of those, not on the Kindle yet"`
	Books    []Book `json:"books" jsonschema:"most recently added first"`
	NextPage *int   `json:"next_page,omitempty" jsonschema:"set when there are more"`
}

type searchIn struct {
	Query string `json:"query,omitempty" jsonschema:"part of a title or series name; empty lists the newest books"`
	Page
}

type booksOut struct {
	Books    []Book `json:"books"`
	NextPage *int   `json:"next_page,omitempty" jsonschema:"set when there are more"`
}

type seriesListIn struct {
	Query string `json:"query,omitempty" jsonschema:"part of a series name; empty lists all"`
	Page
}

// Series is one series on the list.
type Series struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	Volumes int    `json:"volumes" jsonschema:"volumes the reader can see"`
	OnShelf int    `json:"on_shelf" jsonschema:"of those, on the reader's shelf"`
}

type seriesListOut struct {
	Series   []Series `json:"series"`
	NextPage *int     `json:"next_page,omitempty"`
}

type seriesIn struct {
	SeriesID int64 `json:"series_id" jsonschema:"from list_series or a book's series_id"`
}

type seriesOut struct {
	Name  string `json:"name"`
	Books []Book `json:"books" jsonschema:"in volume order"`
}

func next(n, page int) *int {
	if n <= pageSize {
		return nil
	}
	p := page + 1
	return &p
}

func newServer(db Store) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "hondana", Title: "ほんだな", Version: Version}, &mcp.ServerOptions{Instructions: instructions})
	readOnly := &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)}

	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_shelf",
		Title:       "本棚を見る",
		Description: "List the books on the reader's shelf, most recently added first, with whether each is on their Kindle yet.",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in Page) (*mcp.CallToolResult, shelfOut, error) {
		id, err := memberID(req)
		if err != nil {
			return nil, shelfOut{}, err
		}
		page := max(in.Page, 0)
		bs, err := db.ShelfBooks(ctx, id, pageSize, page*pageSize)
		if err != nil {
			return nil, shelfOut{}, err
		}
		total, waiting, err := db.ShelfCounts(ctx, id)
		if err != nil {
			return nil, shelfOut{}, err
		}
		out := shelfOut{Total: total, Waiting: waiting, NextPage: next(len(bs), page)}
		out.Books = toBooks(bs[:min(len(bs), pageSize)])
		return nil, out, nil
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "search_books",
		Title:       "本をさがす",
		Description: "Search the books the reader may pick, by part of a title or series name (newest first). Each says whether it is on the shelf.",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in searchIn) (*mcp.CallToolResult, booksOut, error) {
		id, err := memberID(req)
		if err != nil {
			return nil, booksOut{}, err
		}
		page := max(in.Page.Page, 0)
		bs, err := db.SearchBooks(ctx, id, strings.TrimSpace(in.Query), pageSize, page*pageSize)
		if err != nil {
			return nil, booksOut{}, err
		}
		return nil, booksOut{Books: toBooks(bs[:min(len(bs), pageSize)]), NextPage: next(len(bs), page)}, nil
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_series",
		Title:       "シリーズ一覧",
		Description: "List the series the reader can see, by name, with how many volumes are on their shelf.",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in seriesListIn) (*mcp.CallToolResult, seriesListOut, error) {
		id, err := memberID(req)
		if err != nil {
			return nil, seriesListOut{}, err
		}
		page := max(in.Page.Page, 0)
		vs, err := db.FamilySeries(ctx, id, strings.TrimSpace(in.Query), false, pageSize, page*pageSize)
		if err != nil {
			return nil, seriesListOut{}, err
		}
		out := seriesListOut{Series: []Series{}, NextPage: next(len(vs), page)}
		for _, v := range vs[:min(len(vs), pageSize)] {
			out.Series = append(out.Series, Series{ID: v.ID, Name: v.Name, Volumes: v.Volumes, OnShelf: v.OnShelf})
		}
		return nil, out, nil
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "get_series",
		Title:       "シリーズの巻",
		Description: "List the volumes of one series the reader can see, in order, with which are on their shelf.",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in seriesIn) (*mcp.CallToolResult, seriesOut, error) {
		id, err := memberID(req)
		if err != nil {
			return nil, seriesOut{}, err
		}
		bs, err := db.SeriesBooks(ctx, id, in.SeriesID)
		if err != nil {
			return nil, seriesOut{}, err
		}
		if len(bs) == 0 {
			return nil, seriesOut{}, fmt.Errorf("no series %d", in.SeriesID)
		}
		return nil, seriesOut{Name: bs[0].SeriesName, Books: toBooks(bs)}, nil
	})
	return s
}
