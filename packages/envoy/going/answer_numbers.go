package going

import (
	"iter"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/contracts/keyshape"
)

func answerNumbers(text string) iter.Seq[int64] {
	return func(yield func(int64) bool) {
		for number := range numbersEnding(text) {
			if !yield(number) {
				return
			}
		}
	}
}

func numbersEnding(text string) iter.Seq2[int64, int] {
	return func(yield func(int64, int) bool) {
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
				if number, ok := wholeNumber(text[start:end]); ok && !yield(number, end) {
					return
				}
			}
			start = end
		}
	}
}

// AnswerPhrases yields each whole number that text writes on its own, as AnswerNumbers does, with
// the words of what it counts, in lower case: a percent sign that follows it, or else the words
// that follow it up to the first that ends a noun phrase, such as "closed" and "issues" in "11
// closed issues in FERRY", or else the one word that follows it, or none when no word follows on
// its line.
func AnswerPhrases(text string) iter.Seq2[int64, []string] {
	return func(yield func(int64, []string) bool) {
		for number, end := range numbersEnding(text) {
			if !yield(number, phraseAt(text[end:])) {
				return
			}
		}
	}
}

const phraseWords = 3

var phraseEnds = func() map[string]bool {
	ends := map[string]bool{}
	for _, word := range strings.Fields("a an the of in on at by for from to with and or but nor is are was were be been being has have had " +
		"do does did that which who whom whose than as per this these those it its their there so since until while when where after " +
		"before into over under about each every all not no") {
		ends[word] = true
	}
	return ends
}()

func phraseAt(rest string) []string {
	unit := unitAt(rest)
	if unit == "%" {
		return []string{unit}
	}
	var words []string
	for len(words) < phraseWords {
		rest = strings.TrimLeft(rest, " \t\u00a0")
		end := strings.IndexFunc(rest, func(c rune) bool { return !unicode.IsLetter(c) && c != '-' })
		if end < 0 {
			end = len(rest)
		}
		word := strings.Trim(strings.ToLower(rest[:end]), "-")
		if word == "" || phraseEnds[word] {
			break
		}
		words, rest = append(words, word), rest[end:]
		if next, _ := utf8.DecodeRuneInString(rest); next != ' ' && next != '\t' && next != '\u00a0' {
			break
		}
	}
	if len(words) == 0 && unit != "" {
		words = []string{unit}
	}
	return words
}

func unitAt(rest string) string {
	rest = strings.TrimLeft(rest, " \t\u00a0")
	if strings.HasPrefix(rest, "%") {
		return "%"
	}
	end := strings.IndexFunc(rest, func(c rune) bool { return !unicode.IsLetter(c) })
	if end < 0 {
		end = len(rest)
	}
	return strings.ToLower(rest[:end])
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

var (
	isoDates   = regexp.MustCompile(`\b[0-9]{4}-[0-9]{2}-[0-9]{2}`)
	fourDigits = regexp.MustCompile(`[0-9]{4}`)
)

// AnswerYears yields the year of each date that text writes, such as 3 December 2024 or
// 2024-12-03.
func AnswerYears(text string) iter.Seq[int64] {
	return func(yield func(int64) bool) {
		for _, dates := range []*regexp.Regexp{wordDates, isoDates} {
			for _, date := range dates.FindAllString(text, -1) {
				if year, ok := wholeNumber(fourDigits.FindString(date)); ok && !yield(year) {
					return
				}
			}
		}
	}
}

func givesACount(text string, counts map[int64]bool) bool {
	for number := range answerNumbers(text) {
		if counts == nil || counts[number] {
			return true
		}
	}
	return false
}

var (
	numberForm    = regexp.MustCompile(`[0-9]+(?:[.,][0-9]+)*`)
	groupedDigits = regexp.MustCompile(`^[0-9]{1,3}(?:,[0-9]{3})+(?:\.[0-9]+)?$`)
	notNumbers    = regexp.MustCompile(`\]\([^()\s]*\)|(?:\[[0-9]+\])+(?:[^(0-9]|$)|[A-Za-z][A-Za-z0-9+.-]*://[^\s|)]+|\b` + keyshape.ProjectNumberShape + `\b|\b[A-Za-z][A-Za-z0-9]*_\w+\b|` +
		`\b[0-9A-Fa-f]{8}(?:-[0-9A-Fa-f]{4}){3}-[0-9A-Fa-f]{12}\b|(?:\b|T)[0-9]{1,2}:[0-9]{2}(?::[0-9]{2}(?:\.[0-9]+)?)?`)
	hexIDs = regexp.MustCompile(`\b[0-9a-f]*[a-f][0-9a-f]*\b`)
)

// NumberForms yields each number that text writes, in the form that it writes it: every run of
// digits with the points and commas between them, such as 7.5 in "7.5 days" or 9 in "9d", and
// 1200 for 1,200. A run of digits that is part of a key such as DEMO-7, of an id such as a
// session's, a commit's or ses_01a2d1d8, of a reference such as [2], of the target of a link, of
// a date or of a time is no number of it.
// The words of a link are read as any other words.
func NumberForms(text string) iter.Seq[string] {
	return func(yield func(string) bool) {
		var parts [][]int
		for _, pattern := range []*regexp.Regexp{notNumbers, wordDates, isoDates} {
			parts = append(parts, pattern.FindAllStringIndex(text, -1)...)
		}
		for _, at := range hexIDs.FindAllStringIndex(text, -1) {
			if at[1]-at[0] >= 7 && strings.ContainsAny(text[at[0]:at[1]], "0123456789") {
				parts = append(parts, at)
			}
		}
		for _, at := range numberForm.FindAllStringIndex(text, -1) {
			if slices.ContainsFunc(parts, func(part []int) bool { return part[0] < at[1] && at[0] < part[1] }) {
				continue
			}
			form := text[at[0]:at[1]]
			if groupedDigits.MatchString(form) {
				form = strings.ReplaceAll(form, ",", "")
			}
			if !yield(form) {
				return
			}
		}
	}
}

// AnswerNumbers yields each whole number that text writes on its own: not a part of a key, a
// date, a time or a version.
func AnswerNumbers(text string) iter.Seq[int64] { return answerNumbers(text) }
