package going

import (
	"iter"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

func answerNumbers(text string) iter.Seq[int64] {
	return func(yield func(int64) bool) {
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

func digitAt(text string, at int) bool { return at < len(text) && '0' <= text[at] && text[at] <= '9' }

func joinsDigits(c rune) bool { return c == '_' || unicode.IsLetter(c) || unicode.IsDigit(c) }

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

func wholeNumber(run string) (int64, bool) {
	number, err := strconv.ParseInt(strings.ReplaceAll(run, ",", ""), 10, 64)
	return number, err == nil
}

var wordDates = func() *regexp.Regexp {
	month := `(?:January|February|March|April|May|June|July|August|September|October|November|December|Jan|Feb|Mar|Apr|Jun|Jul|Aug|Sept?|Oct|Nov|Dec)\.?`
	day, year := `(?:[1-9]|[12][0-9]|3[01])`, `[0-9]{4}`
	days := day + `(?:\s*(?:-|–|to|and)\s*` + day + `)?`
	return regexp.MustCompile(`\b` + month + `\s+(?:` + day + `(?:,?\s+` + year + `)?|` + year + `)\b|\b` +
		days + `\s+` + month + `(?:,?\s+` + year + `)?\b`)
}()

func givesACount(text string, counts map[int64]bool) bool {
	for number := range answerNumbers(text) {
		if counts == nil || counts[number] {
			return true
		}
	}
	return false
}

// AnswerNumbers yields each whole number that text writes on its own: not a part of a key, a
// date, a time or a version.
func AnswerNumbers(text string) iter.Seq[int64] { return answerNumbers(text) }
