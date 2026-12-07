package store

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// SeriesOrder is the reading order of one series, one line per position:
// a fragment of a volume's title ("傷物語", "番外編"), or "#n" / "#n-m" for
// the volumes the built-in guess numbered n to m.
type SeriesOrder struct {
	Series string
	Lines  []string
}

// orderEntry is one position of an order.
type orderEntry struct {
	key string // normalised title fragment, or ""
	vol int    // volume number when key is ""
}

// orderKey is how titles and fragments are compared: NFKC (full-width
// letters and brackets become ASCII), without spaces or brackets, so that
// "猫物語　（白）" and "猫物語(白)" are the same.
func orderKey(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || strings.ContainsRune("()[]{}「」『』【】〈〉《》", r) {
			return -1
		}
		return r
	}, norm.NFKC.String(s))
}

// parseOrder expands the lines of an order into positions.
func parseOrder(lines []string) ([]orderEntry, error) {
	var out []orderEntry
	for _, l := range lines {
		l = strings.TrimSpace(norm.NFKC.String(l))
		if l == "" {
			continue
		}
		if rest, ok := strings.CutPrefix(l, "#"); ok {
			from, to, isRange := strings.Cut(rest, "-")
			a, err := strconv.Atoi(strings.TrimSpace(from))
			if err != nil || a < 0 {
				return nil, fmt.Errorf("「%s」: # の後は巻数か 1-9 のような範囲にしてください", l)
			}
			b := a
			if isRange {
				if b, err = strconv.Atoi(strings.TrimSpace(to)); err != nil || b < a || b-a > 500 {
					return nil, fmt.Errorf("「%s」: 範囲が正しくありません", l)
				}
			}
			for v := a; v <= b; v++ {
				out = append(out, orderEntry{vol: v})
			}
			continue
		}
		out = append(out, orderEntry{key: orderKey(l)})
	}
	return out, nil
}

// orderPosition is where a book goes in an order: the position of the
// longest title fragment it contains ("続・終物語" over "終物語(上)"), else
// of its volume number, else after every listed position in volume order,
// so a book the order does not know yet (a new volume) comes last.
func orderPosition(entries []orderEntry, title string, vol int) int {
	key := orderKey(title)
	best, bestLen := 0, 0
	for i, e := range entries {
		if e.key != "" && len(e.key) > bestLen && strings.Contains(key, e.key) {
			best, bestLen = i+1, len(e.key)
		}
	}
	if best > 0 {
		return best
	}
	if vol > 0 {
		for i, e := range entries {
			if e.key == "" && e.vol == vol {
				return i + 1
			}
		}
	}
	return len(entries) + 1 + max(vol, 0)
}

func (s *Store) seriesOrderLines(ctx context.Context, q execQuerier) ([]SeriesOrder, error) {
	rows, err := q.QueryContext(ctx, `SELECT series, line FROM series_orders ORDER BY series, line_no`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SeriesOrder
	for rows.Next() {
		var series, line string
		if err := rows.Scan(&series, &line); err != nil {
			return nil, err
		}
		if n := len(out); n == 0 || out[n-1].Series != series {
			out = append(out, SeriesOrder{Series: series})
		}
		out[len(out)-1].Lines = append(out[len(out)-1].Lines, line)
	}
	return out, rows.Err()
}

// SeriesOrders lists the orders by series name.
func (s *Store) SeriesOrders(ctx context.Context) ([]SeriesOrder, error) {
	return s.seriesOrderLines(ctx, s.db)
}

// SetSeriesOrder replaces the order of a series (no lines removes it) and
// re-sorts its books. It returns how many books moved.
func (s *Store) SetSeriesOrder(ctx context.Context, series string, lines []string) (int, error) {
	series = strings.TrimSpace(series)
	if series == "" {
		return 0, fmt.Errorf("シリーズ名を入れてください")
	}
	var clean []string
	for _, l := range lines {
		if l = strings.TrimSpace(l); l != "" {
			clean = append(clean, l)
		}
	}
	if _, err := parseOrder(clean); err != nil {
		return 0, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM series_orders WHERE series = ?`, series); err != nil {
		return 0, err
	}
	for i, l := range clean {
		if _, err := tx.ExecContext(ctx, `INSERT INTO series_orders (series, line_no, line) VALUES (?, ?, ?)`, series, i+1, l); err != nil {
			return 0, err
		}
	}
	n, err := s.applyOrders(ctx, tx)
	if err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

// applyOrders sets series_order for every book from its series' order, or
// clears it when the series has none. Callers run it after anything that
// moves books between series or changes an order. It returns how many
// books changed.
func (s *Store) applyOrders(ctx context.Context, q execQuerier) (int, error) {
	list, err := s.seriesOrderLines(ctx, q)
	if err != nil {
		return 0, err
	}
	orders := map[string][]orderEntry{}
	for _, o := range list {
		es, err := parseOrder(o.Lines)
		if err != nil {
			continue // checked when saved
		}
		orders[o.Series] = es
	}
	rows, err := q.QueryContext(ctx, `
		SELECT b.asin, b.title, COALESCE(sr.name, ''), COALESCE(b.series_index, 0), b.series_order
		FROM books b LEFT JOIN series sr ON sr.id = b.series_id`)
	if err != nil {
		return 0, err
	}
	type change struct {
		asin string
		pos  any
	}
	var todo []change
	for rows.Next() {
		var asin, title, series string
		var vol int
		var cur sql.NullInt64
		if err := rows.Scan(&asin, &title, &series, &vol, &cur); err != nil {
			rows.Close()
			return 0, err
		}
		es, ok := orders[series]
		switch {
		case !ok && cur.Valid:
			todo = append(todo, change{asin, nil})
		case ok:
			if p := orderPosition(es, title, vol); !cur.Valid || cur.Int64 != int64(p) {
				todo = append(todo, change{asin, p})
			}
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for _, c := range todo {
		if _, err := q.ExecContext(ctx, `UPDATE books SET series_order = ? WHERE asin = ?`, c.pos, c.asin); err != nil {
			return 0, err
		}
	}
	return len(todo), nil
}
