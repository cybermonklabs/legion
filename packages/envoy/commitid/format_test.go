package commitid

import (
	"strings"
	"testing"
)

func TestFormatNameIsGitsNameOfAWholeIDsFormatAndNothingElse(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ id, want string }{
		{"4b825dc642cb6eb9a060e54bf8d69288fbee4904", "sha1"},
		{"6ef19b41225c5369f1c104d45d8d85efa9b057b53b14b4b9b939dd74decc5321", "sha256"},
		{strings.Repeat("0", 40), "sha1"},
		{strings.Repeat("0", 64), "sha256"},
		{"", ""},
		{strings.Repeat("a", 7), ""},
		{strings.Repeat("a", 39), ""},
		{strings.Repeat("a", 41), ""},
		{strings.Repeat("a", 63), ""},
		{strings.Repeat("a", 65), ""},
		{strings.Repeat("a", 104), ""},
		{strings.Repeat("A", 40), ""},
		{strings.Repeat("A", 64), ""},
		{strings.Repeat("g", 40), ""},
		{strings.Repeat("g", 64), ""},
		{strings.Repeat("a", 40) + "\n", ""},
		{strings.Repeat("a", 64) + "\n", ""},
		{"\n" + strings.Repeat("a", 40), ""},
	} {
		if got := FormatName(tc.id); got != tc.want {
			t.Errorf("FormatName(%q) = %q, want %q", tc.id, got, tc.want)
		}
	}
}

func TestHexLengthNamesOnlySupportedObjectFormats(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		want int
		ok   bool
	}{
		{"sha1", 40, true},
		{"sha256", 64, true},
		{"", 0, false},
		{"SHA256", 0, false},
		{"sha512", 0, false},
	} {
		if got, ok := HexLength(tc.name); got != tc.want || ok != tc.ok {
			t.Errorf("HexLength(%q) = %d, %t; want %d, %t", tc.name, got, ok, tc.want, tc.ok)
		}
	}
}
