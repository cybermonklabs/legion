package placeholder_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/placeholder"
)

// TestMintDrawsExactlyTheFormCipheraddrHolds: every placeholder Mint draws, under the secret
// release's prefix and each minted kind's, is one cipheraddr.WholePlaceholder takes, and the draws
// under each prefix use every character of cipheraddr.PlaceholderAlphabet. A client checks a
// placeholder against cipheraddr's form alone (cipherclient's AirlockPlaceholder), so this test
// keeps the drawing and that form one: a Mint that drew another length, or a character outside
// the alphabet, fails the first clause, and one that dropped a character of it fails the second.
// 1,000 draws are 32,000 characters, so a uniform draw of 62 leaves one out with a chance below
// 62 * (61/62)^32000, about 10^-224.
func TestMintDrawsExactlyTheFormCipheraddrHolds(t *testing.T) {
	const draws = 1000
	longest := "abcdefghijklmnopqrstuvwxyz"[:cipheraddr.MaxMintedWord]
	for _, prefix := range []string{
		cipheraddr.PlaceholderPrefix,
		cipheraddr.MintedPlaceholderPrefix(oauthwire.AirlockResultsWord),
		cipheraddr.MintedPlaceholderPrefix("approve"),
		cipheraddr.MintedPlaceholderPrefix(longest),
	} {
		seen := make(map[byte]bool, len(cipheraddr.PlaceholderAlphabet))
		for range draws {
			drawn, err := placeholder.Mint(prefix)
			if err != nil {
				t.Fatal(err)
			}
			if !cipheraddr.WholePlaceholder(drawn, prefix) {
				t.Fatalf("cipheraddr.WholePlaceholder(%q, %q) = false for a draw of Mint(%q)", drawn, prefix, prefix)
			}
			for i := len(prefix); i < len(drawn); i++ {
				seen[drawn[i]] = true
			}
		}
		var missing strings.Builder
		for i := range len(cipheraddr.PlaceholderAlphabet) {
			if c := cipheraddr.PlaceholderAlphabet[i]; !seen[c] {
				missing.WriteByte(c)
			}
		}
		if missing.Len() > 0 {
			t.Fatalf("%d draws of Mint(%q) never drew %q of cipheraddr.PlaceholderAlphabet", draws, prefix, missing.String())
		}
	}
}
