package store

import (
	"context"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// Titles as the dashboard has them, shuffled.
var monogatari = []string{
	"余物語", "傷物語 (講談社ＢＯＸ)", "傾物語 (講談社ＢＯＸ)", "囮物語 (講談社ＢＯＸ)", "宵物語 (講談社ＢＯＸ)",
	"忍物語 (講談社ＢＯＸ)", "恋物語 (講談社ＢＯＸ)", "愚物語 (講談社ＢＯＸ)", "憑物語 (講談社ＢＯＸ)", "戦物語",
	"扇物語", "接物語", "撫物語 (講談社ＢＯＸ)", "暦物語 (講談社ＢＯＸ)", "業物語 (講談社ＢＯＸ)", "混物語",
	"猫物語　（白） (講談社ＢＯＸ)", "猫物語　（黒） (講談社ＢＯＸ)", "短物語", "結物語 (講談社ＢＯＸ)",
	"続・終物語 (講談社ＢＯＸ)", "花物語 (講談社ＢＯＸ)", "鬼物語 (講談社ＢＯＸ)", "鳥物語",
	"偽物語（上） (講談社ＢＯＸ)", "化物語（上）", "死物語　上", "終物語　（上） (講談社ＢＯＸ)",
	"化物語（中）", "終物語　（中） (講談社ＢＯＸ)", "偽物語（下） (講談社ＢＯＸ)", "化物語（下）",
	"死物語　下", "終物語　（下） (講談社ＢＯＸ)",
}

var monogatariOrder = []string{"化物語（上）", "化物語（中）", "化物語（下）", "傷物語", "偽物語（上）", "偽物語（下）", "猫物語（黒）", "猫物語（白）", "傾物語", "花物語", "囮物語", "鬼物語", "恋物語", "憑物語", "暦物語", "終物語（上）", "終物語（中）", "終物語（下）", "続・終物語", "愚物語", "業物語", "撫物語", "結物語", "忍物語", "宵物語", "混物語", "余物語", "扇物語", "死物語（上）", "死物語（下）", "戦物語", "短物語", "接物語", "鳥物語"}

func sortByOrder(t *testing.T, lines []string, titles []string, vols map[string]int) []string {
	t.Helper()
	es, err := parseOrder(lines)
	if err != nil {
		t.Fatal(err)
	}
	out := append([]string(nil), titles...)
	sort.SliceStable(out, func(i, j int) bool {
		return orderPosition(es, out[i], vols[out[i]]) < orderPosition(es, out[j], vols[out[j]])
	})
	return out
}

func TestOrderMonogatari(t *testing.T) {
	got := sortByOrder(t, monogatariOrder, monogatari, nil)
	for i, title := range got {
		if !strings.Contains(orderKey(title), orderKey(monogatariOrder[i])) {
			t.Errorf("position %d: %s, want %s", i+1, title, monogatariOrder[i])
		}
	}
	es, _ := parseOrder(monogatariOrder)
	seen := map[int]string{}
	for _, title := range monogatari {
		p := orderPosition(es, title, 0)
		if prev, dup := seen[p]; dup {
			t.Errorf("%s and %s share position %d", prev, title, p)
		}
		seen[p] = title
	}
	if p := orderPosition(es, "新物語", 0); p != len(monogatariOrder)+1 {
		t.Errorf("unknown volume at %d, want the end", p)
	}
}

func TestOrderNumberedWithExtra(t *testing.T) {
	const base = "魔導具師ダリヤはうつむかない　～今日から自由な職人ライフ～"
	vols := map[string]int{}
	var titles []string
	for v := 16; v >= 1; v-- {
		title := base + "　" + strconv.Itoa(v) + " (MFブックス)"
		vols[title] = v
		titles = append(titles, title)
	}
	extra := base + "　番外編 (MFブックス)"
	titles = append(titles, extra)
	got := sortByOrder(t, []string{"#1-9", "番外編", "#10-15"}, titles, vols)
	if got[9] != extra {
		t.Errorf("番外編 at %d: %v", indexOf(got, extra)+1, got)
	}
	for i, title := range got {
		want := i + 1
		if i > 9 {
			want = i
		}
		if title != extra && vols[title] != want {
			t.Errorf("position %d: volume %d", i+1, vols[title])
		}
	}
}

func indexOf(xs []string, x string) int {
	for i, y := range xs {
		if y == x {
			return i
		}
	}
	return -1
}

func TestParseOrderErrors(t *testing.T) {
	for _, bad := range [][]string{{"#"}, {"#a"}, {"#9-1"}, {"#1-x"}} {
		if _, err := parseOrder(bad); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
	es, err := parseOrder([]string{" ", "＃１－３", "番外編"})
	if err != nil || len(es) != 4 || es[2].vol != 3 || es[3].key != "番外編" {
		t.Errorf("full-width range: %+v %v", es, err)
	}
}

func TestSeriesOrderStore(t *testing.T) {
	ctx := context.Background()
	s, mom := newTestStore(t)
	if _, err := s.ApplySnapshot(ctx, LibrarySnapshot{
		Books: []Book{
			{ASIN: "H1", Title: "涼宮ハルヒの溜息 「涼宮ハルヒ」シリーズ (角川スニーカー文庫)"},
			{ASIN: "H2", Title: "涼宮ハルヒの憂鬱 「涼宮ハルヒ」シリーズ (角川スニーカー文庫)"},
			{ASIN: "H3", Title: "涼宮ハルヒの消失 「涼宮ハルヒ」シリーズ (角川スニーカー文庫)"},
		},
		Complete: true,
	}); err != nil {
		t.Fatal(err)
	}
	s.SetDefaultVisible(ctx, true)
	list, err := s.FamilySeries(ctx, mom.ID, "", false, 10, 0)
	if err != nil || len(list) != 1 {
		t.Fatalf("series: %+v %v", list, err)
	}
	asins := func() string {
		bs, err := s.SeriesBooks(ctx, mom.ID, list[0].ID)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, b := range bs {
			out = append(out, b.ASIN)
		}
		return strings.Join(out, ",")
	}
	// The seeded order (migration 0007) puts 憂鬱, 溜息, 消失 in order.
	if got := asins(); got != "H2,H1,H3" {
		t.Errorf("seeded order: %s", got)
	}
	if _, err := s.SetSeriesOrder(ctx, "涼宮ハルヒ", []string{"消失", "溜息"}); err != nil {
		t.Fatal(err)
	}
	if got := asins(); got != "H3,H1,H2" {
		t.Errorf("edited order: %s", got)
	}
	if _, err := s.SetSeriesOrder(ctx, "涼宮ハルヒ", nil); err != nil {
		t.Fatal(err)
	}
	if got := asins(); got == "" {
		t.Error("no books after removing the order")
	}
	os, _ := s.SeriesOrders(ctx)
	for _, o := range os {
		if o.Series == "涼宮ハルヒ" {
			t.Error("order not removed")
		}
	}
	if _, err := s.SetSeriesOrder(ctx, "x", []string{"#a"}); err == nil {
		t.Error("bad line saved")
	}
}
