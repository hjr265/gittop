package main

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
)

func TestTruncate(t *testing.T) {
	tests := []struct {
		in   string
		w    int
		want string
	}{
		{"Alice", 5, "Alice"},
		{"Alice Smith", 8, "Alice S…"},
		{"漢字テスト", 6, "漢字…"},
		{"বাংলা", 5, "বাংলা"},
		{"🎉🎉🎉", 4, "🎉…"},
	}
	for _, tt := range tests {
		if got := truncate(tt.in, tt.w, "…"); got != tt.want {
			t.Errorf("truncate(%q, %d) = %q, want %q", tt.in, tt.w, got, tt.want)
		}
	}
	for _, s := range []string{"মোঃ রফিকুল ইসলাম", "ক্ষুদ্র ♻️ 👨‍👩‍👧 é", "漢字\tテスト"} {
		for w := 1; w <= 20; w++ {
			got := truncate(s, w, "…")
			if !utf8.ValidString(got) || textWidth(got) > w {
				t.Errorf("truncate(%q, %d) = %q, %d cells", s, w, got, textWidth(got))
			}
		}
	}
}

// checkFits reports lines of view that are not valid UTF-8 or are wider than
// width cells.
func checkFits(t *testing.T, view string, width int) {
	t.Helper()
	if !utf8.ValidString(view) {
		t.Errorf("view is not valid UTF-8:\n%q", view)
	}
	for _, line := range strings.Split(view, "\n") {
		if w := textWidth(line); w > width {
			t.Errorf("line is %d cells wide, want at most %d: %q", w, width, ansi.Strip(line))
		}
	}
}

func TestTruncateLeft(t *testing.T) {
	if got, want := truncateLeft("internal/ui/table.go", 10, "..."), "...able.go"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	for _, s := range []string{"ডকুমেন্ট/বাংলা/পড়ুন.md", "文書/設計/読んでください.md"} {
		for w := 3; w <= 30; w++ {
			got := truncateLeft(s, w, "…")
			if !utf8.ValidString(got) || textWidth(got) > w {
				t.Errorf("truncateLeft(%q, %d) = %q, %d cells", s, w, got, textWidth(got))
			}
		}
	}
}

func TestLogPageNonASCII(t *testing.T) {
	p := newCommitsPage(nil)
	p.commits = []CommitInfo{
		{Hash: "0123456789", Author: "মোঃ রফিকুল ইসলাম", Message: "বাংলা অনুবাদ যোগ করা হলো এবং বানান ঠিক করা হলো", Date: time.Now()},
		{Hash: "0123456789", Author: "山田太郎山田太郎山田太郎", Message: "翻訳を追加して誤字を直しました翻訳を追加して誤字を直しました", Date: time.Now()},
	}
	checkFits(t, p.View(70, 12), 70)

	p.showDiff = true
	p.diff = "+\tfmt.Println(\"বাংলা অনুবাদ যোগ করা হলো এবং বানান ঠিক করা হলো\")\n-翻訳を追加して誤字を直しました翻訳を追加して誤字を直しました"
	lines := strings.SplitN(p.View(40, 12), "\n", 4) // Skip the header.
	checkFits(t, lines[3], 40)
}

func TestListPagesNonASCII(t *testing.T) {
	ApplyTheme(DefaultTheme())
	now := time.Now()
	// A byte cut can land between characters by luck, so try several offsets.
	for _, prefix := range []string{"", "a", "ab"} {
		name := prefix + "মোঃ রফিকুল ইসলাম 山田太郎山田太郎"
		path := "ডকুমেন্ট/文書/設計/অনেক-লম্বা-একটি-ফাইলের-নাম-読んでください" + prefix + ".md"

		branches := newBranchesPage()
		branches.branches, branches.loaded = []BranchInfo{{Name: name, Author: name, LastCommit: now}}, true

		releases := newReleasesPage()
		releases.tags = []TagInfo{{Name: name, Date: now}, {Name: name, Date: now.AddDate(0, -1, 0)}}
		cadence := newReleasesPage()
		cadence.tags, cadence.view = releases.tags, viewReleaseCadence

		health := newHealthPage()
		health.lineCounts = map[string]int{path: 10}
		health.files = []FileHealthInfo{{Path: path, Lines: 10}}

		ranked := newContributorsPage()
		ranked.commits = []CommitInfo{{Author: name, Date: now}}
		ranked.authors = []authorInfo{{
			Name: name, Commits: 1, FirstCommit: now, LastCommit: now,
			TopFiles: []authorFileCount{{Path: path, Commits: 1}},
		}}

		checkFits(t, branches.View(100, 20), 100)
		checkFits(t, releases.View(100, 20), 100)
		checkFits(t, cadence.View(100, 20), 100)
		checkFits(t, health.View(80, 20), 80)
		checkFits(t, ranked.renderLeftPanel(30, 20), 30)
		checkFits(t, ranked.renderActivityLinePanel(30, 20), 30)
		// The right panel starts with the author's full name; skip past it.
		right := strings.SplitN(ranked.renderRightPanel(40, 40), "Top Files", 2)
		checkFits(t, right[1], 40)
	}
}

func TestContributorsViewDoesNotOverflow(t *testing.T) {
	ApplyTheme(DefaultTheme())
	now := time.Now()
	p := newContributorsPage()
	p.commits = []CommitInfo{{Author: "মোঃ রফিকুল ইসলাম", Date: now}}
	p.authors = []authorInfo{{Name: "মোঃ রফিকুল ইসলাম", Commits: 1, FirstCommit: now, LastCommit: now}}
	checkFits(t, p.View(100, 30), 100)
}
