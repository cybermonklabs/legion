package cipheraddr

import (
	"fmt"
	"strings"
)

// The form of a placeholder lives here, outside internal/cipher/placeholder, so that a client
// that checks a placeholder it was handed (internal/cipherclient's AirlockPlaceholder) links no
// code that draws one: internal/cipher/placeholder mints placeholders from crypto/rand, which the
// intake receiver's import guard keeps out of the receiver. internal/cipher/placeholder defines
// its form names from these.

// PlaceholderPrefix opens every placeholder the broker hands a command in place of a value its
// proxy holds, of a kind that sets no placeholder_prefix: a kind of the profiles file that sets one
// opens its placeholders with that prefix in place of this one (proxyrules.Kind.PlaceholderPrefix).
// internal/cipher/placeholder.Prefix, by which the broker mints and masks placeholders, and
// packages/daemon's leakguard.TokenChildKeeps, which tells a gh directory's placeholder by its
// text, read it, so both read one string.
const PlaceholderPrefix = "agent-secrets-placeholder-"

// MaxMintedWord is the longest word a minted kind's prefix may hold (MintedPlaceholderPrefix).
const MaxMintedWord = 16

// MintedPlaceholderPrefix opens the placeholder of a grant of a capability the broker mints and
// holds (requests.MintedKind): PlaceholderPrefix, the kind's word and a hyphen. The hyphen is no
// character of PlaceholderAlphabet, so no placeholder of a secret's release starts with a minted
// prefix, and the proxy tells the store that holds a placeholder by its text alone. word is 1 to
// MaxMintedWord lower-case ASCII letters, which is what the log mask reads as a kind's word; any
// other word panics, since every word is a constant of the code that names its kind.
func MintedPlaceholderPrefix(word string) string {
	if word == "" || len(word) > MaxMintedWord {
		panic(fmt.Sprintf("placeholder: a minted kind's word is 1 to %d letters, not %q", MaxMintedWord, word))
	}
	for i := range len(word) {
		if word[i] < 'a' || word[i] > 'z' {
			panic(fmt.Sprintf("placeholder: a minted kind's word is lower-case ASCII letters, not %q", word))
		}
	}
	return PlaceholderPrefix + word + "-"
}

// PlaceholderAlphabet and PlaceholderLength are what follows a prefix: 32 characters of 62, so
// about 190 bits, which nobody guesses and no birthday collision reaches. The broker's log mask
// reads a placeholder as a prefix and at most PlaceholderLength characters of PlaceholderAlphabet
// after it.
const (
	PlaceholderAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	PlaceholderLength   = 32
)

// WholePlaceholder is whether text is a placeholder internal/cipher/placeholder.Mint(prefix) can
// draw and nothing more: prefix, then PlaceholderLength characters of PlaceholderAlphabet.
func WholePlaceholder(text, prefix string) bool {
	tail, ok := strings.CutPrefix(text, prefix)
	return ok && len(tail) == PlaceholderLength && strings.Trim(tail, PlaceholderAlphabet) == ""
}

// ASCIILetterOrDigit is whether b is an ASCII letter or digit, the left-boundary rule for a
// kind's own placeholder_prefix: a kind prefix right after one of these does not open a
// placeholder. The proxy's leftover scan and the broker's log mask both call this function for
// the one rule.
func ASCIILetterOrDigit(b byte) bool {
	return 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z' || '0' <= b && b <= '9'
}
