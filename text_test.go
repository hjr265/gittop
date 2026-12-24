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
