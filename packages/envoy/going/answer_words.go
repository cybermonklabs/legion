package going

import (
	"slices"
	"strings"
	"unicode"
)

// The word rules of the answer's check: the word lists it reads the words and the answer by, and
// the functions, which hold no run state, that read whether the words ask about the blocks between
// issues.

// The words the question and its answer are read by where they ask about the blocks between
// issues (asksOfLinks, linksClaim, uncoveredDenial), lower case.
var (
	// blockWords name a block between issues wherever they stand in a denial, in the words or in
	// the answer, but for a "block" or "blocks" of the words that names a block of a document
	// (asksOfLinks).
	blockWords = []string{"block", "blocks", "blocked", "blocking", "blocker", "blockers", "unblocked", "blocked_by"}
	// documentBlockWords name a kind of block a Dispatch document holds. A "block" or "blocks"
	// right after one of them that itself follows a word among documentDeterminers, or a
	// possessive, a word ending in "'s" or "’s", as in "the ask block on DEMO-7's spec" and
	// "DEMO-7's check blocks", is a block of a document, not a block between issues; one after
	// any other word, as in "can you check blocks on DEMO-30?", is a verb's object, a block
	// between issues (asksOfLinks).
	documentBlockWords  = []string{"ask", "decision", "check", "requirement"}
	documentDeterminers = []string{"the", "a", "an", "its", "this", "that", "these", "those", "each", "every"}
	// sessionNouns and issueNouns are the nouns of what an issue's and a session's items hold. An
	// issue noun beside a word among blockWords asks about the blocks between issues, and so does
	// such a word alone on an issue's page; words that write a session noun do not (asksOfLinks).
	sessionNouns = []string{"session", "sessions", "agent", "agents", "claim", "claims"}
	issueNouns   = []string{"issue", "issues"}
	// roleNouns name a session by its role: "role" and each Legion role. Words that write one ask
	// about a session, as words that write a session noun do, and never about the blocks between
	// issues (asksOfLinks).
	roleNouns = []string{"role", "roles", "architect", "architects", "planner", "planners", "implementer", "implementers",
		"tester", "testers", "reviewer", "reviewers", "merger", "mergers", "controller", "controllers"}
)

// wordsOf is each word text writes: a run of letters, digits, hyphens, underscores and
// apostrophes (wordRune), so an issue key such as DEMO-7 and blocked_by are one word each.
func wordsOf(text string) []string {
	return strings.FieldsFunc(text, func(r rune) bool { return !wordRune(r) })
}

// wordRune reports whether r is a rune of a word (wordsOf): a letter, a digit, a hyphen, an
// underscore or an apostrophe.
func wordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("-_'’", r)
}

// writesAny reports whether text writes one of words, which are lower case, as a whole word in any
// case (wordsOf).
func writesAny(text string, words []string) bool {
	return slices.ContainsFunc(wordsOf(text), func(word string) bool { return slices.Contains(words, strings.ToLower(word)) })
}

// asksOfLinks reports whether words, typed on the page of the issue page names or of none, ask
// about the blocks between issues: they write a word among blockWords, other than a block of a
// document (ofDocument); an issue noun (issueNouns) or an issue key (issueKeys), which they need
// not write where page names an issue; and no session noun (sessionNouns) and no role noun
// (roleNouns), which ask about a session. Each is a whole word, a word of those lists in any case
// (wordsOf). So "how many blocked issues are in DEMO?", "what does DEMO-30 block?", "is there a
// block on DEMO-31?", "can you check blocks on DEMO-30?" and, on DEMO-30's page, "whats blocked
// by this" ask about them, and "what does the ask block on DEMO-7's spec ask?" does not, nor do
// "which agents are blocked on a person?", "is the agent on DEMO-7 blocked?" and, on DEMO-30's
// page, "is the implementer blocked?", which the roster answers.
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

// ofDocument reports whether the word of written at at is a block of a document: a "block" or
// "blocks", in any case, right after a word among documentBlockWords that itself follows a word
// among documentDeterminers or a possessive, a word ending in "'s" or "’s". So the "block" of
// "the ask block on DEMO-7's spec" and the "blocks" of "DEMO-7's check blocks" are a document's,
// and the "blocks" of "can you check blocks on DEMO-30?" is not.
func ofDocument(written []string, at int) bool {
	if word := strings.ToLower(written[at]); (word != "block" && word != "blocks") || at < 2 ||
		!slices.Contains(documentBlockWords, strings.ToLower(written[at-1])) {
		return false
	}
	before := strings.ToLower(written[at-2])
	return slices.Contains(documentDeterminers, before) || strings.HasSuffix(before, "'s") || strings.HasSuffix(before, "’s")
}
