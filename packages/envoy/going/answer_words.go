package going

import (
	"slices"
	"strings"
	"unicode"
)

var (
	blockWords          = []string{"block", "blocks", "blocked", "blocking", "blocker", "blockers", "unblocked", "blocked_by"}
	documentBlockWords  = []string{"ask", "decision", "check", "requirement"}
	documentDeterminers = []string{"the", "a", "an", "its", "this", "that", "these", "those", "each", "every"}
	sessionNouns        = []string{"session", "sessions", "agent", "agents", "claim", "claims"}
	issueNouns          = []string{"issue", "issues"}
	roleNouns           = []string{"role", "roles", "architect", "architects", "planner", "planners", "implementer", "implementers",
		"tester", "testers", "reviewer", "reviewers", "merger", "mergers", "controller", "controllers"}
)

func wordsOf(text string) []string {
	return strings.FieldsFunc(text, func(r rune) bool { return !wordRune(r) })
}

func wordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("-_'’", r)
}

func writesAny(text string, words []string) bool {
	return slices.ContainsFunc(wordsOf(text), func(word string) bool { return slices.Contains(words, strings.ToLower(word)) })
}

func asksOfLinks(words, page string) bool {
	written := wordsOf(words)
	link := false
	for at, word := range written {
		word = strings.ToLower(word)
		if slices.Contains(sessionNouns, word) || slices.Contains(roleNouns, word) {
			return false
		}
		link = link || slices.Contains(blockWords, word) && !ofDocument(written, at)
	}
	return link && (writesAny(words, issueNouns) || issueKeys.MatchString(words) || page != "")
}

func ofDocument(written []string, at int) bool {
	if word := strings.ToLower(written[at]); (word != "block" && word != "blocks") || at < 2 ||
		!slices.Contains(documentBlockWords, strings.ToLower(written[at-1])) {
		return false
	}
	before := strings.ToLower(written[at-2])
	return slices.Contains(documentDeterminers, before) || strings.HasSuffix(before, "'s") || strings.HasSuffix(before, "’s")
}
