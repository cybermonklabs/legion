package cipheraddr

import (
	"fmt"
	"strings"
)

const PlaceholderPrefix = "agent-secrets-placeholder-"

const MaxMintedWord = 16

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

const (
	PlaceholderAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	PlaceholderLength   = 32
)

func WholePlaceholder(text, prefix string) bool {
	tail, ok := strings.CutPrefix(text, prefix)
	return ok && len(tail) == PlaceholderLength && strings.Trim(tail, PlaceholderAlphabet) == ""
}

func ASCIILetterOrDigit(b byte) bool {
	return 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z' || '0' <= b && b <= '9'
}
