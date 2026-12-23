package placeholder_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/placeholder"
)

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
