package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

func TestPageStep(t *testing.T) {
	tests := []struct {
		key  string
		rows int
		want int
	}{
		{"pgdown", 20, 20},
		{"pgup", 20, -20},
		{"ctrl+d", 20, 10},
		{"ctrl+u", 20, -10},
		// Always move at least one row, even before the first render.
		{"pgdown", 0, 1},
		{"ctrl+u", 1, -1},
		{"j", 20, 0},
	}
	for _, tt := range tests {
		got := pageStep(tt.key, tt.rows)
		if got != tt.want {
			t.Errorf("pageStep(%q, %d) = %d, want %d", tt.key, tt.rows, got, tt.want)
		}
	}
}

func TestResampleCounts(t *testing.T) {
	counts := func(cs ...int) []DayStat {
		stats := make([]DayStat, len(cs))
		for i, c := range cs {
			stats[i] = DayStat{Count: c}
		}
		return stats
	}
	tests := []struct {
		name  string
		stats []DayStat
		slots int
		want  []float64
	}{
		{"empty", nil, 4, nil},
		{"no slots", counts(1, 2), 0, nil},
		{"exact fit", counts(1, 2, 3), 3, []float64{1, 2, 3}},
		{"stretch evenly", counts(1, 2), 4, []float64{1, 1, 2, 2}},
		{"stretch unevenly", counts(1, 2, 3), 4, []float64{1, 2, 3, 3}},
		{"squeeze evenly", counts(1, 3, 2, 6), 2, []float64{2, 4}},
		{"squeeze unevenly", counts(3, 1, 2, 4, 6), 2, []float64{2, 4}},
	}
	for _, tt := range tests {
		got := resampleCounts(tt.stats, tt.slots)
		if !slices.Equal(got, tt.want) {
			t.Errorf("resampleCounts [%s] = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestFormatAxisValue(t *testing.T) {
	tests := []struct {
		v    float64
		want string
	}{
		{0, "0"},
		{4, "4"},
		{2.5, "2.5"},
		{0.25, "0.2"},
		{12.4, "12"},
	}
	for _, tt := range tests {
		if got := formatAxisValue(tt.v); got != tt.want {
			t.Errorf("formatAxisValue(%v) = %q, want %q", tt.v, got, tt.want)
		}
	}
}

func TestBarChartFillsWidth(t *testing.T) {
	ApplyTheme(DefaultTheme())
	stats := []DayStat{
		{Date: time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC), Count: 1},
		{Date: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC), Count: 1},
		{Date: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), Count: 1},
	}
	const width = 60
	for _, symbol := range []GraphSymbol{GraphBlock, GraphBraille} {
		lines := strings.Split(renderBarChart(stats, GranularityYearly, width, 12, symbol), "\n")
		// lines[2] is the top chart row: "  " + 3-wide axis label + " ┤" + cells.
		got := lipgloss.Width(strings.TrimRight(lines[2], " ")) - 7
		if got != width-chartPadding {
			t.Errorf("symbol %d: chart is %d cells wide, want %d", symbol, got, width-chartPadding)
		}
	}
}

func TestBarChartLabelsNotClipped(t *testing.T) {
	ApplyTheme(DefaultTheme())
	// 17 years stretched over 50 columns puts the last label at the right edge.
	var stats []DayStat
	for y := 1970; y <= 1986; y++ {
		stats = append(stats, DayStat{Date: time.Date(y, 1, 1, 0, 0, 0, 0, time.UTC), Count: 1})
	}
	lines := strings.Split(renderBarChart(stats, GranularityYearly, 60, 12, GraphBlock), "\n")
	for _, line := range lines {
		if !strings.Contains(line, "1970") {
			continue
		}
		for _, label := range strings.Fields(line) {
			if len(label) != 4 {
				t.Errorf("clipped label %q in %q", label, line)
			}
		}
		return
	}
	t.Fatal("label line not found")
}

func TestCommitsPagePaging(t *testing.T) {
	p := newCommitsPage(nil)
	p.Update(commitsDataMsg{commits: make([]CommitInfo, 100)})
	p.View(80, 23) // 20 visible rows

	tests := []struct {
		key  tea.KeyMsg
		want int
	}{
		{tea.KeyMsg{Type: tea.KeyPgDown}, 20},
		{tea.KeyMsg{Type: tea.KeyCtrlD}, 30},
		{tea.KeyMsg{Type: tea.KeyPgUp}, 10},
		{tea.KeyMsg{Type: tea.KeyCtrlU}, 0},
		{tea.KeyMsg{Type: tea.KeyPgUp}, 0},
		{tea.KeyMsg{Type: tea.KeyEnd}, 99},
		{tea.KeyMsg{Type: tea.KeyPgDown}, 99},
		{tea.KeyMsg{Type: tea.KeyHome}, 0},
	}
	for _, tt := range tests {
		p.Update(tt.key)
		p.View(80, 23)
		if p.cursor != tt.want {
			t.Errorf("after %q cursor = %d, want %d", tt.key.String(), p.cursor, tt.want)
		}
	}
}

func TestWheelScrollsCommits(t *testing.T) {
	p := newCommitsPage(nil)
	p.Update(commitsDataMsg{commits: make([]CommitInfo, 100)})
	p.View(80, 23)

	down := tea.MouseMsg{Button: tea.MouseButtonWheelDown, Action: tea.MouseActionPress}
	up := tea.MouseMsg{Button: tea.MouseButtonWheelUp, Action: tea.MouseActionPress}

	p.Update(down)
	p.Update(down)
	if p.cursor != 2*wheelRows {
		t.Errorf("after two wheel downs cursor = %d, want %d", p.cursor, 2*wheelRows)
	}
	p.Update(up)
	p.Update(up)
	p.Update(up)
	if p.cursor != 0 {
		t.Errorf("after three wheel ups cursor = %d, want 0", p.cursor)
	}
}

func TestTabAt(t *testing.T) {
	bar := model{width: 200}.viewTabBar()
	for i, name := range tabNames {
		x := lipgloss.Width(bar[:strings.Index(bar, name)])
		if got := tabAt(x); got != i {
			t.Errorf("tabAt(%d) = %d, want %d (%s)", x, got, i, name)
		}
	}
	if got := tabAt(lipgloss.Width(strings.TrimRight(bar, " ")) + 5); got != -1 {
		t.Errorf("tabAt past the last tab = %d, want -1", got)
	}
}

func TestBindingAt(t *testing.T) {
	m := model{width: 200, activeTab: TabActivity, pages: make([]Page, len(tabNames))}
	bar := m.viewBottomBar()
	bindings := m.bottomBindings()
	for _, b := range bindings {
		x := lipgloss.Width(bar[:strings.Index(bar, b.desc)])
		got, ok := bindingAt(bindings, x)
		if !ok || got.desc != b.desc {
			t.Errorf("bindingAt(%d) = %q, %v, want %q", x, got.desc, ok, b.desc)
		}
	}
	if _, ok := bindingAt(bindings, lipgloss.Width(strings.TrimRight(bar, " "))+5); ok {
		t.Errorf("bindingAt past the last binding found a binding")
	}
}

func TestOptionRowAt(t *testing.T) {
	labels := []string{"Color theme", "Truecolor", "Graph symbol", "Mouse"}
	sizes := []struct{ width, height int }{{100, 27}, {101, 28}, {80, 21}, {120, 40}}
	for _, size := range sizes {
		lines := strings.Split(model{}.viewOptions(size.width, size.height), "\n")
		for want, label := range labels {
			found := false
			for y, line := range lines {
				idx := strings.Index(line, label)
				if idx < 0 {
					continue
				}
				found = true
				x := lipgloss.Width(line[:idx])
				row, inside := optionRowAt(x, y, size.width, size.height)
				if !inside || row != want {
					t.Errorf("%dx%d: optionRowAt(%d, %d) = %d, %v, want %d, true", size.width, size.height, x, y, row, inside, want)
				}
			}
			if !found {
				t.Errorf("%dx%d: option %q not rendered", size.width, size.height, label)
			}
		}
		if _, inside := optionRowAt(0, 0, size.width, size.height); inside {
			t.Errorf("%dx%d: optionRowAt(0, 0) is inside the menu", size.width, size.height)
		}
	}
}

func TestContributorsSortByLines(t *testing.T) {
	day := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	commit := func(author string, add, del int) CommitInfo {
		return CommitInfo{Author: author, Date: day, Additions: add, Deletions: del}
	}
	commits := []CommitInfo{
		commit("Many Small", 1, 0),
		commit("Many Small", 2, 1),
		commit("Many Small", 1, 1),
		commit("One Big", 400, 100),
		commit("Middle", 10, 5),
		commit("Middle", 20, 0),
	}
	names := func(p *contributorsPage) []string {
		var ns []string
		for _, a := range p.authors {
			ns = append(ns, a.Name)
		}
		return ns
	}
	byCommits := []string{"Many Small", "Middle", "One Big"}
	byLines := []string{"One Big", "Middle", "Many Small"}

	p := newContributorsPage()
	p.Update(commitsDataMsg{commits: commits})
	if got := names(p); !slices.Equal(got, byCommits) {
		t.Fatalf("ranked by commits = %v, want %v", got, byCommits)
	}

	// Without line stats, sorting by lines asks for them and keeps the order.
	_, cmd := p.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'s'}})
	if cmd == nil {
		t.Fatal("sorting by lines without line stats returned no command")
	}
	if _, ok := cmd().(needLineStatsMsg); !ok {
		t.Errorf("sorting by lines returned %T, want needLineStatsMsg", cmd())
	}
	if got := names(p); !slices.Equal(got, byCommits) {
		t.Errorf("ranked before line stats load = %v, want %v", got, byCommits)
	}

	// Select "Middle"; the selection follows it when the order changes.
	p.cursor = 1
	p.Update(commitsDataMsg{commits: commits, lines: true})
	if got := names(p); !slices.Equal(got, byLines) {
		t.Fatalf("ranked by lines = %v, want %v", got, byLines)
	}
	if a := p.authors[0]; a.Additions != 400 || a.Deletions != 100 {
		t.Errorf("One Big has +%d -%d, want +400 -100", a.Additions, a.Deletions)
	}
	if got := p.authors[p.cursor].Name; got != "Middle" {
		t.Errorf("selected %q after resort, want Middle", got)
	}
	if view := p.View(80, 20); !strings.Contains(view, "[s]ort  Commits / Lines ") || !strings.Contains(view, "One Big    ███████████ 500") {
		t.Errorf("ranked view does not show line counts:\n%s", view)
	}

	// Sorting again goes back to commits, with no load needed.
	if _, cmd := p.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'s'}}); cmd != nil {
		t.Error("sorting by commits returned a command")
	}
	if got := names(p); !slices.Equal(got, byCommits) {
		t.Errorf("ranked by commits again = %v, want %v", got, byCommits)
	}
}

func TestContributorsListFitsHeight(t *testing.T) {
	ApplyTheme(DefaultTheme())
	day := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var commits []CommitInfo
	for i := range 50 {
		commits = append(commits, CommitInfo{Author: fmt.Sprintf("Author %02d", i), Date: day})
	}
	p := newContributorsPage()
	p.Update(commitsDataMsg{commits: commits})

	const height = 20
	for _, view := range []contributorsView{viewRankedList, viewActivityLine} {
		p.view = view
		if got := lipgloss.Height(p.View(100, height)); got > height {
			t.Errorf("%s view is %d lines tall, want at most %d", contributorsViewNames[view], got, height)
		}
	}
}
