package placeholder_test

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"math"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/placeholder"
)

// mintFrom has Mint draw from draws alone, and requires it to take all of them.
func mintFrom(t *testing.T, draws []byte, prefix string) string {
	t.Helper()
	source := bytes.NewReader(draws)
	saved := rand.Reader
	rand.Reader = source
	defer func() { rand.Reader = saved }()
	drawn, err := placeholder.Mint(prefix)
	if err != nil {
		t.Fatal(err)
	}
	if source.Len() != 0 {
		t.Fatalf("Mint(%q) took %d of the %d bytes it was given; want one 8-byte draw for each of the 32 characters", prefix, len(draws)-source.Len(), len(draws))
	}
	return drawn
}

func TestWholeTakesThePrefixAndExactlyLengthCharactersOfTheAlphabet(t *testing.T) {
	prefix := placeholder.MintedPrefix("result")
	body := placeholder.Alphabet[:placeholder.Length]
	refuse := func(t *testing.T, name, text string) {
		t.Helper()
		if placeholder.Whole(text, prefix) {
			t.Errorf("%s: Whole(%q, %q) = true", name, text, prefix)
		}
	}

	// Mint reduces each character's own 64-bit draw modulo 62. The draws below put every residue
	// at every position, and the reduction's edges at every position, under each kind of prefix
	// (a minted word of 1, 6, 7 and 16 letters among them), and the test writes the output each
	// must give, so a Mint wrong at any one of these values fails every time. Mint redraws no
	// value, so no draw is refused. This subtest replaces crypto/rand.Reader, so it runs alone.
	t.Run("accepts/mint-draws", func(t *testing.T) {
		const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
		// 2^64 leaves 16 over a whole number of blocks of 62, so 2^64-17 ends the last whole block.
		edges := []struct {
			draw    uint64
			residue int
		}{{0, 0}, {61, 61}, {62, 0}, {math.MaxUint64 - 16, 61}, {math.MaxUint64 - 15, 0}, {math.MaxUint64, 15}}
		type plan struct {
			draws    [32]uint64
			residues [32]int
		}
		var plans []plan
		for k := range 62 {
			var p plan
			for i := range 32 {
				p.residues[i] = (k + i) % 62
				p.draws[i] = uint64(p.residues[i]) + 62*(uint64(k)<<50|uint64(i))
			}
			plans = append(plans, p)
		}
		for j := range edges {
			var p plan
			for i := range 32 {
				p.draws[i], p.residues[i] = edges[(i+j)%len(edges)].draw, edges[(i+j)%len(edges)].residue
			}
			plans = append(plans, p)
		}
		longest := "abcdefghijklmnopqrstuvwxyz"[:placeholder.MaxMintedWord]
		for _, under := range []string{placeholder.Prefix, prefix, placeholder.MintedPrefix("a"), placeholder.MintedPrefix("approve"), placeholder.MintedPrefix(longest)} {
			for _, p := range plans {
				draws := make([]byte, 8*32)
				want := []byte(under)
				for i := range 32 {
					binary.BigEndian.PutUint64(draws[8*i:], p.draws[i])
					want = append(want, alphabet[p.residues[i]])
				}
				if drawn := mintFrom(t, draws, under); drawn != string(want) {
					t.Fatalf("Mint(%q) from the draws %d = %q; want %q", under, p.draws, drawn, want)
				}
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
