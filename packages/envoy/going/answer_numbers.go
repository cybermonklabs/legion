package going

import (
	"iter"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	dispatchtext "github.com/sjawhar/envoy/internal/dispatch/text"
)

// answerNumbers is each whole number text - an answer, or the words it answers - writes on its
// own, in order: a run of digits, its thousands grouped by commas or not, that no letter, digit,
// underscore, hyphen, slash, full stop or colon comes right before, and that no letter, digit or
// underscore comes right after, nor a hyphen, a full stop or a colon with a digit after it, and
// that is no day or year of a date written with a month's name (wordDates). So the 7 of DEMO-7,
// the 1 of P1, a number in an href, either part of 2.5, every part of a date such as 2026-11-30
// or of a time such as 07:31 or 07:31Z, and the 23 and the 2026 of "November 23, 2026" are none.
func answerNumbers(text string) iter.Seq[int64] {
	return func(yield func(int64) bool) {
		// The dates' spans, in order, past each of which the numbers found move on.
		dates := wordDates.FindAllStringIndex(text, -1)
		for start := 0; start < len(text); {
			if !digitAt(text, start) {
				start++
				continue
			}
			end := digitsEnd(text, start)
			for len(dates) > 0 && dates[0][1] <= start {
				dates = dates[1:]
			}
			before, _ := utf8.DecodeLastRuneInString(text[:start])
			after, size := utf8.DecodeRuneInString(text[end:])
			alone := !joinsDigits(before) && !strings.ContainsRune("-/.:", before) &&
				!joinsDigits(after) && (!strings.ContainsRune("-.:", after) || !digitAt(text, end+size)) &&
				(len(dates) == 0 || start < dates[0][0])
			if alone {
				if number, ok := wholeNumber(text[start:end]); ok && !yield(number) {
					return
				}
			}
			start = end
		}
	}
}

// numberToken is a whole numeric token a block's words write (blockTokens): text is the token as
// written, without its thousands' commas and with an en dash written as a hyphen, numbers the
// whole number each of its runs of digits writes, in order, and alone whether it is one run, a
// number written on its own.
type numberToken struct {
	text    string
	numbers []int64
	alone   bool
}

// tokenText is a token's text as numberToken holds it: its thousands' commas left out, and an en
// dash written as a hyphen, so "1–4" and "1-4" are one token.
var tokenText = strings.NewReplacer(",", "", "–", "-")

// blockTokens is each whole numeric token a block's words - its title or a label it shows
// (Block.shownWords), or the words the block answers - write, in order: runs of digits, each with
// its thousands grouped by commas or not, joined by a full stop, a hyphen, an en dash, a slash or
// a colon between two of them, such as 10, 1.2, 1-4, 1–4 or 3/5. A token is one outside an issue
// key (text.IssueKeyShape), a date such as 2026-11-30 or a month such as 2026-11, a time such as
// 07:31 (isoDates), and a date written with a month's name (wordDates); no letter, digit or
// underscore comes right after it, and none right before it but a letter before a token of two
// runs or more, such as the v of v1.2 or the go of go1.22: so the 1 of P1 writes none. A block
// shows only what its read returned, so a token beside a hyphen is one too, where answerNumbers
// passes such a run over: the 5 of "Top-5", 4.5 and "weeks 1-4". The words the block answers are
// read the same way, so a block may write a token they write whole, such as 1.2 beside v1.2, or a
// number they write on its own, and not a part of a token, such as the 10 of 1.10 (blockNumber).
func blockTokens(text string) iter.Seq[numberToken] {
	return func(yield func(numberToken) bool) {
		// The skipped spans, in order, past each of which the tokens found move on.
		spans := blockSpans.FindAllStringIndex(text, -1)
		for start := 0; start < len(text); {
			if !digitAt(text, start) {
				start++
				continue
			}
			var numbers []int64
			runs, end := 0, start
			for {
				runEnd := digitsEnd(text, end)
				if number, ok := wholeNumber(text[end:runEnd]); ok {
					numbers = append(numbers, number)
				}
				runs, end = runs+1, runEnd
				// The joiner at end, where a run of digits follows it.
				joiner := 0
				if end < len(text) && strings.IndexByte(".-/:", text[end]) >= 0 {
					joiner = 1
				} else if strings.HasPrefix(text[end:], "–") {
					joiner = len("–")
				}
				if joiner == 0 || !digitAt(text, end+joiner) {
					break
				}
				end += joiner
			}
			for len(spans) > 0 && spans[0][1] <= start {
				spans = spans[1:]
			}
			before, _ := utf8.DecodeLastRuneInString(text[:start])
			after, _ := utf8.DecodeRuneInString(text[end:])
			named := joinsDigits(before) && (runs < 2 || !unicode.IsLetter(before))
			if !named && !joinsDigits(after) && (len(spans) == 0 || start < spans[0][0]) {
				if !yield(numberToken{text: tokenText.Replace(text[start:end]), numbers: numbers, alone: runs == 1}) {
					return
				}
			}
			start = end
		}
	}
}

// isoDates are the dates and times a text writes in figures alone: a date such as 2026-11-30, with
// the time after it or not, a month such as 2026-11, and a time such as 07:31, 07:31:05 or 07:31Z.
const isoDates = `\b[0-9]{4}-[0-9]{2}-[0-9]{2}(?:[T ][0-9]{2}:[0-9]{2}(?::[0-9]{2})?Z?)?|\b[0-9]{4}-(?:0[1-9]|1[0-2])\b|\b[0-9]{1,2}:[0-9]{2}(?::[0-9]{2})?Z?`

// blockSpans are the stretches of a block's words whose digits write no token (blockTokens): an
// issue key, a date, a month or a time in figures (isoDates), and a date with a month's name
// (wordDates).
var blockSpans = regexp.MustCompile(`\b` + dispatchtext.IssueKeyShape + `\b|` + isoDates + `|` + wordDates.String())

// digitAt reports whether text holds a digit at at.
func digitAt(text string, at int) bool { return at < len(text) && '0' <= text[at] && text[at] <= '9' }

// joinsDigits reports whether c joins the digits beside it into a word: a letter, a digit or an
// underscore.
func joinsDigits(c rune) bool { return c == '_' || unicode.IsLetter(c) || unicode.IsDigit(c) }

// digitsEnd is the end of the run of digits text writes at start, with its thousands grouped by
// commas or not: a comma that three digits follow, and no fourth, groups thousands.
func digitsEnd(text string, start int) int {
	end := start
	for digitAt(text, end) {
		end++
	}
	for end < len(text) && text[end] == ',' && digitAt(text, end+1) && digitAt(text, end+2) && digitAt(text, end+3) && !digitAt(text, end+4) {
		end += 4
	}
	return end
}

// wholeNumber is the whole number run writes, a run of digits whose thousands commas may group,
// and false where it is too long to be one.
func wholeNumber(run string) (int64, bool) {
	number, err := strconv.ParseInt(strings.ReplaceAll(run, ",", ""), 10, 64)
	return number, err == nil
}

// wordDates are the dates a text writes with a month's name, in full or in its common short form,
// with a full stop after the short form or not: the month, then a day, a day and a year, or a year,
// as in "November 23", "Nov. 23", "November 23, 2026" and "November 2026"; or a day, then the
// month, and a year or not, as in "23 November" and "23 Nov 2026". A day is 1 to 31 and a year
// four digits, so the 41 of "November 41 events" is no day.
var wordDates = func() *regexp.Regexp {
	month := `(?:January|February|March|April|May|June|July|August|September|October|November|December|Jan|Feb|Mar|Apr|Jun|Jul|Aug|Sept?|Oct|Nov|Dec)\.?`
	day, year := `(?:[1-9]|[12][0-9]|3[01])`, `[0-9]{4}`
	return regexp.MustCompile(`\b` + month + `\s+(?:` + day + `(?:,?\s+` + year + `)?|` + year + `)\b|\b` +
		day + `\s+` + month + `(?:,?\s+` + year + `)?\b`)
}()

// givesACount reports whether text writes on its own (answerNumbers) a whole number counts holds,
// or any whole number where counts is nil.
func givesACount(text string, counts map[int64]bool) bool {
	for number := range answerNumbers(text) {
		if counts == nil || counts[number] {
			return true
		}
	}
	return false
}
