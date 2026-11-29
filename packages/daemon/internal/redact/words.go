package redact

import (
	"regexp"
	"slices"
	"strings"
)

// HeldRun is the shortest run of a withheld word's characters a printed text may not hold, compared
// without case: the run the printed-credential tests count as a leak.
const HeldRun = 10

// Word is one text Withheld takes out of what it prints, and what stands in its place.
type Word struct {
	// Text is replaced by Shown wherever a copy of it stands, inside a longer word too.
	Text, Shown string
	// Exact, when set, takes out an exact copy of Text alone: a run of it left in the text does
	// not withhold it. It is for a word whose credential is a part of it, such as the value of a
	// NAME=value word, which is a Word of its own, so the NAME's run does not withhold every
	// line that names the variable.
	Exact bool
}

// Withheld is text with every copy of each word's Text replaced by its Shown, the longest first so
// a word holding another is replaced whole, and ok false, nothing of it to be printed, when what is
// left still holds HeldRun characters in a row of a word that is not Exact, compared without case:
// a program that is not this repository's can quote a word folded, wrapped, escaped or cut short.
// A word shorter than HeldRun is replaced but never withholds the text. It is the one rule the
// daemon prints a child's output by when that output can echo a secret it was handed: a `secrets`
// command's stderr, `private_key_command`'s, and a launch whose prefix carries a credential.
func Withheld(text string, words []Word) (shown string, ok bool) {
	sorted := slices.Clone(words)
	slices.SortStableFunc(sorted, func(a, b Word) int { return len(b.Text) - len(a.Text) })
	for _, word := range sorted {
		if word.Text != "" {
			text = strings.ReplaceAll(text, word.Text, word.Shown)
		}
	}
	folded := strings.ToLower(text)
	for _, word := range sorted {
		if word.Exact {
			continue
		}
		lower := strings.ToLower(word.Text)
		for i := 0; i+HeldRun <= len(lower); i++ {
			if strings.Contains(folded, lower[i:i+HeldRun]) {
				return "", false
			}
		}
	}
	return text, true
}

// tokenHexRun is a run of 8 or more hexadecimal digits: an API key of 32 hex digits holds one, a
// legacy GitHub token of 40 too.
var tokenHexRun = regexp.MustCompile(`[0-9a-f]{8,}`)

// tokenAlphanumericRun is a run of 10 or more letters and digits; one that holds a digit is a
// token's, such as a base36 token's or an access key id's.
var tokenAlphanumericRun = regexp.MustCompile(`[a-z0-9]{10,}`)

// tokenLongRun is a run of 16 or more letters and digits, whether or not it holds a digit: an
// access key id is `AKIA` or `ASIA` and 16 characters of base32, which hold no digit in about 1 id
// of 28. No common provider's variable holds a run that long (`HUGGINGFACE` is 11). It is
// TokenShaped's alone: TokenRun decides what a reader takes (config.keyShape), and a name of 16
// letters that an operator gives a role or a capability is a name there.
var tokenLongRun = regexp.MustCompile(`[a-z0-9]{16,}`)

// TokenRun reports whether text, read in lower case, holds a token's run: a tokenHexRun, or a
// tokenAlphanumericRun that holds a digit.
func TokenRun(text string) bool {
	return tokenRun(strings.ToLower(text))
}

// tokenRun is TokenRun of lower, a text already in lower case.
func tokenRun(lower string) bool {
	if tokenHexRun.MatchString(lower) {
		return true
	}
	for _, run := range tokenAlphanumericRun.FindAllString(lower, -1) {
		if strings.ContainsAny(run, "0123456789") {
			return true
		}
	}
	return false
}

// TokenShaped reports whether name, read in lower case, holds a token's run (TokenRun) or a
// tokenLongRun. It is for a name of a grammar that takes capitals, such as a provider_keys
// variable's, which an upper-case token, such as an access key's id, fits. A real name that holds
// such a run (`DEADBEEF_KEY`, `Python3Utilities`) is token-shaped too.
func TokenShaped(name string) bool {
	lower := strings.ToLower(name)
	return tokenRun(lower) || tokenLongRun.MatchString(lower)
}
