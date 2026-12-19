package placeholder_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/placeholder"
)

// TestWholeTakesThePrefixAndExactlyLengthCharactersOfTheAlphabet: Whole takes a placeholder Mint
// draws, and the prefix followed by the alphabet's first Length characters or its last Length,
// which between them hold all 62. It refuses one character fewer or more, a line break in place of
// a character, and a tail it takes under another prefix.
func TestWholeTakesThePrefixAndExactlyLengthCharactersOfTheAlphabet(t *testing.T) {
	prefix := placeholder.MintedPrefix("result")
	first := placeholder.Alphabet[:placeholder.Length]
	last := placeholder.Alphabet[len(placeholder.Alphabet)-placeholder.Length:]
	drawn, err := placeholder.Mint(prefix)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, text string
		want       bool
	}{
		{"a placeholder Mint drew", drawn, true},
		{"the alphabet's first characters", prefix + first, true},
		{"the alphabet's last characters", prefix + last, true},
		{"one character too few", prefix + first[:placeholder.Length-1], false},
		{"one character too many", prefix + first + last[:1], false},
		{"a line break in place of the last character", prefix + first[:placeholder.Length-1] + "\n", false},
		{"under another minted kind's prefix", placeholder.MintedPrefix("approve") + first, false},
		{"under a release's prefix", placeholder.Prefix + first, false},
	} {
		if got := placeholder.Whole(c.text, prefix); got != c.want {
			t.Errorf("%s: Whole(%q, %q) = %t; want %t", c.name, c.text, prefix, got, c.want)
		}
	}
}
