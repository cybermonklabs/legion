package going

import (
	"iter"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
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
		digit := func(at int) bool { return at < len(text) && '0' <= text[at] && text[at] <= '9' }
		joined := func(c rune) bool { return c == '_' || unicode.IsLetter(c) || unicode.IsDigit(c) }
		// The dates' spans, in order, past each of which the numbers found move on.
		dates := wordDates.FindAllStringIndex(text, -1)
		for start := 0; start < len(text); {
			if !digit(start) {
				start++
				continue
			}
			end := start
			for digit(end) {
				end++
			}
			// A comma that three digits follow, and no fourth, groups thousands.
			for end < len(text) && text[end] == ',' && digit(end+1) && digit(end+2) && digit(end+3) && !digit(end+4) {
				end += 4
			}
			for len(dates) > 0 && dates[0][1] <= start {
				dates = dates[1:]
			}
			before, _ := utf8.DecodeLastRuneInString(text[:start])
			after, size := utf8.DecodeRuneInString(text[end:])
			alone := !joined(before) && !strings.ContainsRune("-/.:", before) &&
				!joined(after) && (!strings.ContainsRune("-.:", after) || !digit(end+size)) &&
				(len(dates) == 0 || start < dates[0][0])
			if alone {
				number, err := strconv.ParseInt(strings.ReplaceAll(text[start:end], ",", ""), 10, 64)
				if err == nil && !yield(number) {
					return
				}
			}
			start = end
		}
	}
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
