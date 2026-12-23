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
	Text, Shown string
	Exact       bool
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

var tokenHexRun = regexp.MustCompile(`(?i)[0-9a-f]{8,}`)

var tokenAlphanumericRun = regexp.MustCompile(`(?i)[a-z0-9]{10,}`)

const tokenLongRun = 16

func alphanumericToken(run string) bool {
	return len(run) >= tokenLongRun || strings.ContainsAny(run, "0123456789")
}

// TokenShaped reports whether name, read in any case, holds a token's run: a tokenHexRun, or a
// tokenAlphanumericRun that holds a digit or is tokenLongRun characters long. It is the one token
// rule of the daemon's printing. A real name that holds such a run (`DEADBEEF_KEY`,
// `Python3Utilities`) is token-shaped too.
func TokenShaped(name string) bool {
	return tokenHexRun.MatchString(name) || slices.ContainsFunc(tokenAlphanumericRun.FindAllString(name, -1), alphanumericToken)
}

// TokenRunsShown is text with every token's run TokenShaped finds replaced by shown, wherever it
// stands and in any case: the text is read whole, never split into words first, so a run inside a
// longer word (`app/<run>`, `--name=<run>`) is found as one written alone is.
func TokenRunsShown(text, shown string) string {
	text = tokenAlphanumericRun.ReplaceAllStringFunc(text, func(run string) string {
		if alphanumericToken(run) {
			return shown
		}
		return run
	})
	return tokenHexRun.ReplaceAllString(text, shown)
}
