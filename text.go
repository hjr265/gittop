package main

import (
	"strings"

	"github.com/charmbracelet/x/ansi"
)

// Text is measured in terminal cells, not bytes, so that names, messages and
// paths in any script are cut between characters and columns stay aligned.

// textWidth returns how many cells s takes. Terminals disagree on some scripts
// and emoji, so the larger of the two common measures is used: text that fits
// by it does not overflow either way.
func textWidth(s string) int {
	if isPlainASCII(s) {
		return len(s) // A tab counts as one cell.
	}
	s = strings.ReplaceAll(s, "\t", "    ") // As lipgloss renders it.
	return max(ansi.StringWidth(s), ansi.StringWidthWc(s))
}

// truncate cuts s to at most w cells, ending it with tail if anything was cut.
func truncate(s string, w int, tail string) string {
	if textWidth(s) <= w {
		return s
	}
	if !isPlainASCII(s) {
		s = strings.ReplaceAll(s, "\t", "    ")
	}
	used, end := textWidth(tail), 0
	for end < len(s) {
		c := firstCharacter(s[end:])
		if used += textWidth(c); used > w {
			break
		}
		end += len(c)
	}
	return s[:end] + tail
}

// firstCharacter returns the first character of s as a reader sees it, which
// may be several runes, such as a letter and its vowel sign.
func firstCharacter(s string) string {
	c, _ := ansi.FirstGraphemeCluster(s, ansi.GraphemeWidth)
	return c
}

// truncateLeft cuts the start off s so that it takes at most w cells, beginning
// it with prefix if anything was cut. It keeps the end of a long path.
func truncateLeft(s string, w int, prefix string) string {
	if textWidth(s) <= w {
		return s
	}
	for s != "" && textWidth(prefix)+textWidth(s) > w {
		s = s[len(firstCharacter(s)):]
	}
	return prefix + s
}

// padRight adds spaces to s until it takes w cells.
func padRight(s string, w int) string {
	return s + strings.Repeat(" ", max(0, w-textWidth(s)))
}

// trimExcess drops trailing spaces that would make a line of view wrap. lipgloss
// pads lines by the narrower measure, which is too much for some scripts in
// terminals that use the wider one.
func trimExcess(view string, width int) string {
	lines := strings.Split(view, "\n")
	for i, line := range lines {
		wide := ansi.StringWidthWc(line)
		if over := min(wide-width, wide-ansi.StringWidth(line)); over > 0 {
			spaces := len(line) - len(strings.TrimRight(line, " "))
			lines[i] = line[:len(line)-min(over, spaces)]
		}
	}
	return strings.Join(lines, "\n")
}

// isPlainASCII reports whether every byte of s is ASCII and s has no escape
// sequences, so that its bytes are its cells.
func isPlainASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 || s[i] == 0x1b {
			return false
		}
	}
	return true
}
