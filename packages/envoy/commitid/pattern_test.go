package commitid

import (
	"regexp"
	"strings"
	"testing"
)

func TestEitherCasePatternMatchesOnlyWholeIDsWhenEmbedded(t *testing.T) {
	t.Parallel()
	pattern := regexp.MustCompile(`^commit/` + EitherCasePattern() + `/check$`)
	if got := pattern.NumSubexp(); got != 0 {
		t.Errorf("embedded pattern has %d capture groups, want none", got)
	}
	for _, tc := range []struct {
		name string
		id   string
		want bool
	}{
		{"lowercase SHA-1", strings.Repeat("0123abcd", 5), true},
		{"uppercase SHA-1", strings.Repeat("0123ABCD", 5), true},
		{"mixed case SHA-1", strings.Repeat("aB0f", 10), true},
		{"lowercase SHA-256", strings.Repeat("0123abcd", 8), true},
		{"uppercase SHA-256", strings.Repeat("0123ABCD", 8), true},
		{"mixed case SHA-256", strings.Repeat("aB0f", 16), true},
		{"zero SHA-1", strings.Repeat("0", 40), true},
		{"zero SHA-256", strings.Repeat("0", 64), true},
		{"empty", "", false},
		{"abbreviation", strings.Repeat("a", 7), false},
		{"39 digits", strings.Repeat("a", 39), false},
		{"41 digits", strings.Repeat("a", 41), false},
		{"63 digits", strings.Repeat("a", 63), false},
		{"65 digits", strings.Repeat("a", 65), false},
		{"concatenated IDs", strings.Repeat("a", 104), false},
		{"nonhex SHA-1", strings.Repeat("g", 40), false},
		{"nonhex SHA-256", strings.Repeat("G", 64), false},
		{"leading byte SHA-1", "x" + strings.Repeat("a", 40), false},
		{"trailing byte SHA-1", strings.Repeat("a", 40) + "x", false},
		{"leading byte SHA-256", "x" + strings.Repeat("a", 64), false},
		{"trailing byte SHA-256", strings.Repeat("a", 64) + "x", false},
		{"leading newline SHA-1", "\n" + strings.Repeat("a", 40), false},
		{"trailing newline SHA-1", strings.Repeat("a", 40) + "\n", false},
		{"leading newline SHA-256", "\n" + strings.Repeat("a", 64), false},
		{"trailing newline SHA-256", strings.Repeat("a", 64) + "\n", false},
		{"leading space", " " + strings.Repeat("a", 40), false},
		{"trailing space", strings.Repeat("a", 64) + " ", false},
		{"leading NUL", "\x00" + strings.Repeat("a", 40), false},
		{"trailing NUL", strings.Repeat("a", 64) + "\x00", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			text := "commit/" + tc.id + "/check"
			match := pattern.FindString(text)
			if got := match != ""; got != tc.want {
				t.Fatalf("embedded pattern matched %q = %v, want %v", tc.id, got, tc.want)
			}
			if tc.want && match != text {
				t.Errorf("embedded pattern matched only %q of %q", match, text)
			}
		})
	}
}

func TestAbbreviatedPatternMatchesOnlyHexIDsWithinItsBounds(t *testing.T) {
	t.Parallel()
	pattern := regexp.MustCompile(`^commit/(` + AbbreviatedPattern(7) + `)/check$`)
	for _, tc := range []struct {
		name string
		id   string
		want bool
	}{
		{"empty", "", false},
		{"six digits", strings.Repeat("a", 6), false},
		{"seven lowercase digits", "abc0123", true},
		{"seven uppercase digits", "ABC0123", true},
		{"SHA-1", strings.Repeat("aB0f", 10), true},
		{"41 digits", strings.Repeat("A", 41), true},
		{"63 digits", strings.Repeat("a", 63), true},
		{"SHA-256", strings.Repeat("aB0f", 16), true},
		{"65 digits", strings.Repeat("a", 65), false},
		{"nonhex", "abc012g", false},
		{"leading byte", "xabc0123", false},
		{"trailing byte", "abc0123x", false},
		{"leading newline", "\nabc0123", false},
		{"trailing newline", "abc0123\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			match := pattern.FindStringSubmatch("commit/" + tc.id + "/check")
			if got := match != nil; got != tc.want {
				t.Fatalf("embedded abbreviation matched %q = %v, want %v", tc.id, got, tc.want)
			}
			if tc.want && (len(match) != 2 || match[1] != tc.id) {
				t.Errorf("embedded captures = %q, want only the ID %q", match, tc.id)
			}
		})
	}
}
