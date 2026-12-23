package placeholder_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/placeholder"
)

// TestWholeTakesThePrefixAndExactlyLengthCharactersOfTheAlphabet: Whole takes every placeholder
// Mint draws and nothing else. Each refuses/ subtest but the last breaks one clause of the form -
// the prefix, compared byte by byte; exactly Length characters after it; each of them in Alphabet -
// and keeps the others, so a Whole that loses one clause fails that clause's subtest.
// refuses/more-than-one-clause holds the texts that break two clauses at once.
func TestWholeTakesThePrefixAndExactlyLengthCharactersOfTheAlphabet(t *testing.T) {
	prefix := placeholder.MintedPrefix("result")
	body := placeholder.Alphabet[:placeholder.Length]
	refuse := func(t *testing.T, name, text string) {
		t.Helper()
		if placeholder.Whole(text, prefix) {
			t.Errorf("%s: Whole(%q, %q) = true", name, text, prefix)
		}
	}

	// The draws under each prefix use every character of Alphabet between them, so a Mint that
	// dropped one fails here: 1,000 draws are 32,000 characters, and a uniform draw of 62 leaves
	// one out with a chance below 62 * (61/62)^32000, about 10^-224.
	t.Run("accepts/mint-draws", func(t *testing.T) {
		const draws = 1000
		longest := "abcdefghijklmnopqrstuvwxyz"[:placeholder.MaxMintedWord]
		for _, under := range []string{placeholder.Prefix, prefix, placeholder.MintedPrefix("a"), placeholder.MintedPrefix(longest)} {
			seen := make(map[byte]bool, len(placeholder.Alphabet))
			for range draws {
				drawn, err := placeholder.Mint(under)
				if err != nil {
					t.Fatal(err)
				}
				if !placeholder.Whole(drawn, under) {
					t.Fatalf("Whole(%q, %q) = false for a draw of Mint(%q)", drawn, under, under)
				}
				for i := len(under); i < len(drawn); i++ {
					seen[drawn[i]] = true
				}
			}
			var missing strings.Builder
			for i := range len(placeholder.Alphabet) {
				if c := placeholder.Alphabet[i]; !seen[c] {
					missing.WriteByte(c)
				}
			}
			if missing.Len() > 0 {
				t.Fatalf("%d draws of Mint(%q) never drew %q of Alphabet", draws, under, missing.String())
			}
		}
	})

	t.Run("accepts/each-character-at-each-position", func(t *testing.T) {
		for position := range placeholder.Length {
			for _, c := range []byte(placeholder.Alphabet) {
				tail := []byte(strings.Repeat("A", placeholder.Length))
				tail[position] = c
				if text := prefix + string(tail); !placeholder.Whole(text, prefix) {
					t.Fatalf("Whole(%q, %q) = false with %q at position %d", text, prefix, c, position)
				}
			}
		}
		for _, tail := range []string{body, placeholder.Alphabet[len(placeholder.Alphabet)-placeholder.Length:]} {
			if !placeholder.Whole(prefix+tail, prefix) {
				t.Errorf("Whole(%q, %q) = false", prefix+tail, prefix)
			}
		}
	})

	t.Run("refuses/prefix", func(t *testing.T) {
		changed := func(at int) string {
			b := []byte(prefix)
			b[at]++
			return string(b)
		}
		for _, c := range []struct{ name, text string }{
			{"the tail alone", body},
			{"the prefix with its first byte changed", changed(0) + body},
			{"the prefix with a middle byte changed", changed(len(prefix)/2) + body},
			{"the prefix with its last byte changed", changed(len(prefix)-1) + body},
			{"the prefix in upper case", strings.ToUpper(prefix) + body},
			{"a space before", " " + prefix + body},
			{"a line break before", "\n" + prefix + body},
		} {
			refuse(t, c.name, c.text)
		}
	})

	t.Run("refuses/length", func(t *testing.T) {
		for n := 0; n <= 2*placeholder.Length+1; n++ {
			if n == placeholder.Length {
				continue
			}
			tail := make([]byte, n)
			for i := range tail {
				tail[i] = placeholder.Alphabet[i%len(placeholder.Alphabet)]
			}
			if text := prefix + string(tail); placeholder.Whole(text, prefix) {
				t.Errorf("Whole(%q, %q) = true for a tail of %d characters", text, prefix, n)
			}
		}
	})

	t.Run("refuses/alphabet", func(t *testing.T) {
		for _, c := range []struct{ name, text string }{
			{"a CR inside", prefix + body[:16] + "\r" + body[17:]},
			{"a LF inside", prefix + body[:16] + "\n" + body[17:]},
			{"a percent-encoded LF", prefix + body[:29] + "%0A"},
			{"the workflow command mark", prefix + body[:30] + "::"},
			{"an invalid UTF-8 byte", prefix + body[:31] + "\xff"},
			{"a NUL", prefix + body[:31] + "\x00"},
			{"a two-byte letter", prefix + body[:30] + "é"},
			{"a three-byte letter", prefix + "Ａ" + body[:29]},
			{"the Kelvin sign", prefix + body[:29] + "\u212a"},
		} {
			if len(c.text) != len(prefix)+placeholder.Length {
				t.Fatalf("%s: %q is %d bytes, not the form's %d", c.name, c.text, len(c.text), len(prefix)+placeholder.Length)
			}
			refuse(t, c.name, c.text)
		}
		for position := range placeholder.Length {
			for b := range 256 {
				if strings.IndexByte(placeholder.Alphabet, byte(b)) >= 0 {
					continue
				}
				tail := []byte(body)
				tail[position] = byte(b)
				if text := prefix + string(tail); placeholder.Whole(text, prefix) {
					t.Fatalf("Whole(%q, %q) = true with byte %#x at position %d", text, prefix, b, position)
				}
			}
		}
	})

	t.Run("refuses/more-than-one-clause", func(t *testing.T) {
		for _, c := range []struct{ name, text string }{
			{"empty", ""},
			{"a line break after", prefix + body + "\n"},
			{"a space after", prefix + body + " "},
			{"the secret release's prefix", placeholder.Prefix + body},
			{"the approve kind's prefix", placeholder.MintedPrefix("approve") + body},
			{"another word", placeholder.MintedPrefix("other") + body},
			{"a longer word", placeholder.MintedPrefix("results") + body},
		} {
			refuse(t, c.name, c.text)
		}
	})
}
