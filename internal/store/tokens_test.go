package store

import (
	"context"
	"errors"
	"testing"
)

func TestTokens(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	sister, _ := s.AddMember(ctx, Member{Name: "妹", Email: "sis@example.com", Role: RoleFamily, KidsProfileID: "P2"})
	admin, _ := s.AddMember(ctx, Member{Name: "自分", Email: "me@example.com", Role: RoleAdmin})

	if _, err := s.IssueToken(ctx, admin.ID, ""); err == nil {
		t.Error("issued a token to an admin")
	}
	raw, err := s.IssueToken(ctx, sister.ID, "muse")
	if err != nil {
		t.Fatal(err)
	}
	m, err := s.MemberByToken(ctx, raw)
	if err != nil || m.ID != sister.ID {
		t.Fatalf("MemberByToken: %v %v", m, err)
	}
	for _, bad := range []string{"", "hnd_", raw + "x", raw[len(tokenPrefix):]} {
		if _, err := s.MemberByToken(ctx, bad); !errors.Is(err, ErrNotFound) {
			t.Errorf("token %q: %v", bad, err)
		}
	}
	ts, err := s.Tokens(ctx)
	if err != nil || len(ts) != 1 || ts[0].Label != "muse" || ts[0].LastUsedAt.IsZero() {
		t.Fatalf("Tokens: %+v %v", ts, err)
	}
	if err := s.RevokeToken(ctx, ts[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MemberByToken(ctx, raw); !errors.Is(err, ErrNotFound) {
		t.Errorf("revoked token still works: %v", err)
	}
}
