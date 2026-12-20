package going

import (
	"iter"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The word rules of the answer's check: the word lists it reads the words and the answer by, and
// the functions, which hold no run state, that read a denial's kind, a full-answer phrase and
// whether the words ask about the blocks between issues.

// The words a denial is read by (denialKind), and the question and its answer where they ask about
// the blocks between issues (asksOfLinks, linksClaim), lower case.
var (
	// denialEnds end the noun a denial begins with: a preposition, a word that begins a clause,
	// a pronoun, a verb of being or a word of time. Every word after one qualifies that noun.
	denialEnds = []string{"of", "in", "on", "for", "from", "about", "at", "by", "with", "without",
		"to", "into", "under", "over", "across", "within", "since", "after", "before", "during",
		"between", "among", "that", "which", "who", "whom", "whose", "what", "where", "when", "why",
		"how", "and", "or", "but", "nor", "as", "than", "it", "its", "they", "them", "their", "there",
		"this", "these", "those", "is", "are", "was", "were", "be", "been", "yet", "now",
		"currently", "anymore"}
	// blockWords name a block between issues wherever they stand in a denial, in the words or in
	// a sentence of the answer, but for a "block" or "blocks" of the words that names a block of
	// a document (asksOfLinks) and one inside the full-answer phrase of a sentence of the answer
	// (fullAnswerPhrase, linksClaim).
	blockWords = []string{"block", "blocks", "blocked", "blocking", "blocker", "blockers", "unblocked", "blocked_by"}
	// documentBlockWords name a kind of block a Dispatch document holds. A "block" or "blocks"
	// right after one of them that itself follows a word among documentDeterminers, or a
	// possessive, a word ending in "'s" or "’s", as in "the ask block on DEMO-7's spec" and
	// "DEMO-7's check blocks", is a block of a document, not a block between issues; one after
	// any other word, as in "can you check blocks on DEMO-30?", is a verb's object, a block
	// between issues (asksOfLinks).
	documentBlockWords  = []string{"ask", "decision", "check", "requirement"}
	documentDeterminers = []string{"the", "a", "an", "its", "this", "that", "these", "those", "each", "every"}
	// sessionNouns and issueNouns are the nouns of what the roster and read_progress return. An
	// issue noun beside a word among blockWords asks about the blocks between issues, and so does
	// such a word alone on an issue's page; words that write a session noun do not (asksOfLinks).
	sessionNouns = []string{"session", "sessions", "agent", "agents", "claim", "claims"}
	issueNouns   = []string{"issue", "issues"}
	// roleNouns name a session by its role: "role" and each Legion role. Words that write one ask
	// about a session, which the roster answers, as words that write a session noun do, and never
	// about the blocks between issues (asksOfLinks); a denial whose noun is one denies sessions
	// (denialKind).
	roleNouns = []string{"role", "roles", "architect", "architects", "planner", "planners", "implementer", "implementers",
		"tester", "testers", "reviewer", "reviewers", "merger", "mergers", "controller", "controllers"}
	// clauseBreakWords each begin a clause of their own, so one ends the full-answer phrase of a
	// sentence (fullAnswerPhrase).
	clauseBreakWords = []string{"but", "though", "although", "however", "yet", "whereas", "while"}
	// fullAnswerVerbs say what the full answer is, says or shows: the words after one are a claim
	// of their own, such as "DEMO has no blocked issues" in "The full answer is that DEMO has no
	// blocked issues.", so one ends the full-answer phrase of a sentence too (fullAnswerPhrase).
	fullAnswerVerbs = []string{"is", "are", "was", "were", "says", "shows"}
)

// denialKind is what denied, the words a claim of noTextClaim's form says Dispatch lacks
// (deniedThings), names, read narrowly from those words alone: what a block between issues decides
// where one of them is among blockWords; else, by the noun they begin with - past a leading "of",
// the last word, an issue key aside, before a comma, a word among denialEnds or a word ending in
// "ing" after the first - sessions where that noun is among sessionNouns or roleNouns, issues
// where it is among issueNouns, and text otherwise. So "session that claims DEMO-9" and
// "implementer on DEMO-30" name sessions, "DEMO issues in testing" and "of the DEMO issues" name
// issues, and "implementer's report on DEMO-30", "further report of what that comment says" and
// "copy of what the planner reported on DEMO-7" name text: a word such as "planner" that
// qualifies the noun names no session.
func denialKind(denied string) denial {
	if writesAny(denied, blockWords) {
		return deniedLinks
	}
	phrase, _, _ := strings.Cut(denied, ",")
	nouns := wordsOf(phrase)
	if len(nouns) > 0 && strings.EqualFold(nouns[0], "of") {
		nouns = nouns[1:]
	}
	head := ""
	for i, word := range nouns {
		lower := strings.ToLower(word)
		if slices.Contains(denialEnds, lower) || i > 0 && strings.HasSuffix(lower, "ing") {
			break
		}
		if !issueKeys.MatchString(word) {
			head = lower
		}
	}
	switch {
	case slices.Contains(sessionNouns, head) || slices.Contains(roleNouns, head):
		return deniedSessions
	case slices.Contains(issueNouns, head):
		return deniedIssues
	}
	return deniedText
}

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

// leadingWord is the word text opens with (wordsOf), or "" where its first rune is of no word.
func leadingWord(text string) string {
	if end := strings.IndexFunc(text, func(r rune) bool { return !wordRune(r) }); end >= 0 {
		return text[:end]
	}
	return text
}

// writesAny reports whether text writes one of words, which are lower case, as a whole word in any
// case (wordsOf).
func writesAny(text string, words []string) bool {
	return slices.ContainsFunc(wordsOf(text), func(word string) bool { return slices.Contains(words, strings.ToLower(word)) })
}

// fullAnswerMark finds fullAnswerWords in any case.
var fullAnswerMark = regexp.MustCompile(`(?i)` + regexp.QuoteMeta(fullAnswerWords))

// fullAnswerPhrase is where the full-answer phrase of sentence starts and ends: from the first
// fullAnswerWords it writes, in any case, to the first clause break after them, or to the
// sentence's end. A clause break is a semicolon, a colon, a comma whose next word is not "which",
// or a word among clauseBreakWords or fullAnswerVerbs, in any case (wordsOf). So the phrase of
// "This needs the full answer, which reads the links." runs to the sentence's end, that of "This
// needs the full answer, but DEMO-30 blocks no other issue." ends at its comma, and that of "The
// full answer is that DEMO has no blocked issues." ends before its "is". ok is false where
// sentence writes no fullAnswerWords.
func fullAnswerPhrase(sentence string) (start, end int, ok bool) {
	found := fullAnswerMark.FindStringIndex(sentence)
	if found == nil {
		return 0, 0, false
	}
	for at := found[1]; at < len(sentence); {
		r, size := utf8.DecodeRuneInString(sentence[at:])
		switch {
		case r == ';' || r == ':':
			return found[0], at, true
		case r == ',':
			if next := leadingWord(strings.TrimLeftFunc(sentence[at+size:], unicode.IsSpace)); !strings.EqualFold(next, "which") {
				return found[0], at, true
			}
		case wordRune(r):
			word := leadingWord(sentence[at:])
			if lower := strings.ToLower(word); slices.Contains(clauseBreakWords, lower) || slices.Contains(fullAnswerVerbs, lower) {
				return found[0], at, true
			}
			size = len(word)
		}
		at += size
	}
	return found[0], len(sentence), true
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

// sentences is each sentence of text: the text between a full stop, a question mark, an
// exclamation mark or a line's end and the next.
func sentences(text string) iter.Seq[string] {
	return strings.FieldsFuncSeq(text, func(r rune) bool { return strings.ContainsRune(".?!\n", r) })
}
