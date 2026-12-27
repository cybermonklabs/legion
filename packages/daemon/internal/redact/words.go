package redact

import (
	"regexp"
	"slices"
	"strings"
)

const HeldRun = 10

type Word struct {
	Text, Shown string
	Exact       bool
}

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

func TokenShaped(name string) bool {
	return tokenHexRun.MatchString(name) || slices.ContainsFunc(tokenAlphanumericRun.FindAllString(name, -1), alphanumericToken)
}

func TokenRunsShown(text, shown string) string {
	text = tokenAlphanumericRun.ReplaceAllStringFunc(text, func(run string) string {
		if alphanumericToken(run) {
			return shown
		}
		return run
	})
	return tokenHexRun.ReplaceAllString(text, shown)
}
