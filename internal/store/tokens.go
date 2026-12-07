package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

// tokenPrefix marks hondana tokens, so one pasted in the wrong place is
// recognisable.
const tokenPrefix = "hnd_"

// APIToken describes an issued token (never the token itself).
type APIToken struct {
	ID         int64
	MemberID   int64
	MemberName string
	Label      string
	CreatedAt  time.Time
	LastUsedAt time.Time // zero if never used
}

func hashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// IssueToken creates a token for a family member and returns it. It is
// not stored and cannot be shown again.
func (s *Store) IssueToken(ctx context.Context, memberID int64, label string) (string, error) {
	m, err := s.MemberByID(ctx, memberID)
	if err != nil {
		return "", err
	}
	if m.Role != RoleFamily {
		return "", fmt.Errorf("tokens are for family members only; %s is %s", m.Name, m.Role)
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	raw := tokenPrefix + base64.RawURLEncoding.EncodeToString(b)
	if _, err := s.db.ExecContext(ctx, `INSERT INTO api_tokens (member_id, token_hash, label, created_at) VALUES (?, ?, ?, ?)`,
		memberID, hashToken(raw), strings.TrimSpace(label), s.stamp()); err != nil {
		return "", err
	}
	return raw, nil
}

// MemberByToken returns the family member a token belongs to and records
// that it was used. Unknown tokens give ErrNotFound.
func (s *Store) MemberByToken(ctx context.Context, raw string) (Member, error) {
	if !strings.HasPrefix(raw, tokenPrefix) {
		return Member{}, ErrNotFound
	}
	h := hashToken(raw)
	var id, memberID int64
	err := s.db.QueryRowContext(ctx, `SELECT id, member_id FROM api_tokens WHERE token_hash = ?`, h).Scan(&id, &memberID)
	if errors.Is(err, sql.ErrNoRows) {
		return Member{}, ErrNotFound
	}
	if err != nil {
		return Member{}, err
	}
	m, err := s.MemberByID(ctx, memberID)
	if err != nil {
		return Member{}, err
	}
	if m.Role != RoleFamily {
		return Member{}, ErrNotFound // the member became an admin: the token no longer works
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE api_tokens SET last_used_at = ? WHERE id = ?`, s.stamp(), id); err != nil {
		return Member{}, err
	}
	return m, nil
}

// Tokens lists issued tokens, newest first.
func (s *Store) Tokens(ctx context.Context) ([]APIToken, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT t.id, t.member_id, m.name, t.label, t.created_at, COALESCE(t.last_used_at, '')
		FROM api_tokens t JOIN members m ON m.id = t.member_id ORDER BY t.id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []APIToken
	for rows.Next() {
		var t APIToken
		var created, used string
		if err := rows.Scan(&t.ID, &t.MemberID, &t.MemberName, &t.Label, &created, &used); err != nil {
			return nil, err
		}
		t.CreatedAt, _ = time.Parse(time.RFC3339, created)
		t.LastUsedAt, _ = time.Parse(time.RFC3339, used)
		out = append(out, t)
	}
	return out, rows.Err()
}

// RevokeToken deletes a token by ID.
func (s *Store) RevokeToken(ctx context.Context, id int64) error {
	r, err := s.db.ExecContext(ctx, `DELETE FROM api_tokens WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}
