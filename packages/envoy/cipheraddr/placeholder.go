package cipheraddr

import (
	"fmt"
	"strings"
)

// PlaceholderPrefix opens every placeholder the broker hands a command in place of a value its
// proxy holds, of a kind that sets no placeholder_prefix, so a value that leaks into a log or a bug
// report is recognizable for what it is: a string that stands for a secret rather than a secret. A
// kind of the profiles file that sets one opens its placeholders with that prefix in place of this
// one (proxyrules.Kind.PlaceholderPrefix, logmask.AddPrefixes). internal/cipher/placeholder.Prefix,
// by which the broker mints and masks placeholders, and packages/daemon's
// leakguard.TokenChildKeeps, which tells a gh directory's placeholder by its text, read it, so both
// read one string.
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
		panic(fmt.Sprintf("cipheraddr: a minted kind's word is 1 to %d letters, not %q", MaxMintedWord, word))
	}
	for i := range len(word) {
		if word[i] < 'a' || word[i] > 'z' {
			panic(fmt.Sprintf("cipheraddr: a minted kind's word is lower-case ASCII letters, not %q", word))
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

// WholePlaceholder is whether text is prefix, then exactly PlaceholderLength characters of
// PlaceholderAlphabet, and nothing more.
func WholePlaceholder(text, prefix string) bool {
	tail, ok := strings.CutPrefix(text, prefix)
	return ok && len(tail) == PlaceholderLength && strings.Trim(tail, PlaceholderAlphabet) == ""
}
