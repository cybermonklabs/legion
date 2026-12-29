package main

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

type tokenKind int

const (
	kindPhrase tokenKind = iota
	kindKey
	kindTime
	kindDate
	kindNumber
)

type span struct {
	from, to int
	kind     tokenKind
}

const monthNames = `january|february|march|april|may|june|july|august|september|october|november|december`

const numberWords = `zero|one|two|three|four|five|six|seven|eight|nine|ten|eleven|twelve|thirteen|fourteen|fifteen|` +
	`sixteen|seventeen|eighteen|nineteen|twenty|thirty|forty|fifty|sixty|seventy|eighty|ninety|hundred|thousand|million`

var tokenPatterns = []struct {
	kind    tokenKind
	pattern *regexp.Regexp
}{
	{kindDate, regexp.MustCompile(`[0-9]{4}-[0-9]{2}-[0-9]{2}(?:t[0-9:]+z?)?|[0-9]{1,2} (?:` + monthNames + `)(?:,? [0-9]{4})?|(?:` + monthNames + `) [0-9]{1,2}(?:,? [0-9]{4})?`)},
	{kindTime, regexp.MustCompile(`[0-9]{1,2}:[0-9]{2}(?::[0-9]{2})?z?`)},
	{kindKey, regexp.MustCompile(`[a-z][a-z0-9]*-[0-9]+`)},
	{kindNumber, regexp.MustCompile(`[0-9]+(?:[.,][0-9]+)*|(?:` + numberWords + `)`)},
}

func tokens(text string) []span {
	var found []span
	for _, kind := range tokenPatterns {
		for _, at := range kind.pattern.FindAllStringIndex(text, -1) {
			token := span{from: at[0], to: at[1], kind: kind.kind}
			if !tokenBounded(text, token) || slices.ContainsFunc(found, func(other span) bool { return other.from < token.to && token.from < other.to }) {
				continue
			}
			found = append(found, token)
		}
	}
	slices.SortFunc(found, func(a, b span) int { return a.from - b.from })
	return found
}

func tokenBounded(text string, token span) bool {
	if token.from > 0 {
		before, _ := utf8.DecodeLastRuneInString(text[:token.from])
		if joined(before) || before == '-' || token.kind != kindKey && before == '.' {
			return false
		}
	}
	if token.to < len(text) {
		after, _ := utf8.DecodeRuneInString(text[token.to:])
		startsWord := unicode.IsLetter(rune(text[token.from]))
		if unicode.IsDigit(after) || (token.kind == kindKey || startsWord) && joined(after) {
			return false
		}
		if strings.ContainsRune(".,:", after) && token.to+1 < len(text) && unicode.IsDigit(rune(text[token.to+1])) {
			return false
		}
	}
	return true
}

func joined(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_'
}

func kindOf(phrase string) tokenKind {
	for _, token := range tokens(phrase) {
		if token.from == 0 {
			return token.kind
		}
	}
	return kindPhrase
}

func occurrences(text, form string) []span {
	var found []span
	if form == "" {
		return nil
	}
	first, _ := utf8.DecodeRuneInString(form)
	last, _ := utf8.DecodeLastRuneInString(form)
	for start := 0; start <= len(text)-len(form); {
		index := strings.Index(text[start:], form)
		if index < 0 {
			break
		}
		at := start + index
		start = at + 1
		if at > 0 {
			before, _ := utf8.DecodeLastRuneInString(text[:at])
			if (unicode.IsLetter(first) || unicode.IsDigit(first)) && (unicode.IsLetter(before) || unicode.IsDigit(before)) || unicode.IsDigit(first) && strings.ContainsRune("-._", before) {
				continue
			}
		}
		end := at + len(form)
		if unicode.IsDigit(last) && end < len(text) {
			after, _ := utf8.DecodeRuneInString(text[end:])
			if unicode.IsDigit(after) || strings.ContainsRune(".,:", after) && end+1 < len(text) && unicode.IsDigit(rune(text[end+1])) {
				continue
			}
		}
		if unicode.IsLetter(last) {
			for end < len(text) {
				after, size := utf8.DecodeRuneInString(text[end:])
				if !unicode.IsLetter(after) {
					break
				}
				end += size
			}
		}
		found = append(found, span{from: at, to: end})
	}
	return found
}

var sentenceEnd = regexp.MustCompile(`[.!?]+(?:\s+|$)|\n+`)

func sentences(text string) []string {
	var parts []string
	from := 0
	for _, at := range sentenceEnd.FindAllStringIndex(text, -1) {
		parts = append(parts, text[from:at[1]])
		from = at[1]
	}
	return append(parts, text[from:])
}

var negators = []string{
	"not", "no", "never", "nothing", "none", "nobody", "neither", "nor", "without", "cannot",
	"once", "until", "unless", "if", "before",
}

var conjunctions = []string{" and ", " but ", " so ", " though ", " because ", " while "}

func negated(sentence string, from int) bool {
	clause := sentence[:from]
	if cut := strings.LastIndexAny(clause, ",;:("); cut >= 0 {
		clause = clause[cut+1:]
	}
	for _, conjunction := range conjunctions {
		if cut := strings.LastIndex(clause, conjunction); cut >= 0 {
			clause = clause[cut+len(conjunction):]
		}
	}
	words := strings.FieldsFunc(strings.ReplaceAll(clause, "’", "'"), func(r rune) bool { return !unicode.IsLetter(r) && r != '\'' })
	return slices.ContainsFunc(words, func(word string) bool {
		return slices.Contains(negators, word) || strings.HasSuffix(word, "n't")
	})
}

const (
	nearBare  = 80
	nearNamed = 200
)

type alternative struct {
	left, right string
	pair        bool
}

func parseItem(item string) []alternative {
	var alternatives []alternative
	for form := range strings.SplitSeq(strings.ToLower(item), "|") {
		left, right, pair := strings.Cut(form, " ~ ")
		alternatives = append(alternatives, alternative{left: strings.TrimSpace(left), right: strings.TrimSpace(right), pair: pair})
	}
	return alternatives
}

func (a alternative) in(text string) bool {
	carried := ""
	for _, sentence := range sentences(text) {
		held, last := a.inSentence(sentence, carried)
		if held {
			return true
		}
		carried = cmp.Or(last, carried)
		if strings.HasSuffix(sentence, "\n") {
			carried = ""
		}
	}
	return false
}

func (a alternative) inSentence(sentence, carried string) (bool, string) {
	keys := slices.DeleteFunc(tokens(sentence), func(token span) bool { return token.kind != kindKey })
	last := ""
	if len(keys) > 0 {
		last = sentence[keys[len(keys)-1].from:keys[len(keys)-1].to]
	}
	if !a.pair {
		return len(occurrences(sentence, a.left)) > 0, last
	}
	kind, near := a.kind()
	rights := slices.DeleteFunc(occurrences(sentence, a.right), func(right span) bool { return negated(sentence, right.from) })
	if kind == kindKey && len(keys) == 0 && carried == a.left && len(rights) > 0 {
		return true, last
	}
	lefts := occurrences(sentence, a.left)
	kinds := slices.DeleteFunc(tokens(sentence), func(token span) bool { return token.kind != kind })
	for _, right := range rights {
		if slices.ContainsFunc(lefts, func(left span) bool {
			if gap(left, right) > near {
				return false
			}
			if kind == kindPhrase {
				return true
			}
			found := subject(kinds, right, kind == kindKey)
			return found != nil && found.from < left.to && left.from < found.to
		}) {
			return true, last
		}
	}
	return false, last
}

func (a alternative) kind() (tokenKind, int) {
	kind := kindOf(a.left)
	if kind == kindPhrase {
		return kindPhrase, nearNamed
	}
	for _, token := range tokens(a.left) {
		if token.from == 0 && token.to == len(a.left) {
			return kind, nearBare
		}
	}
	return kindPhrase, nearNamed
}

func subject(kinds []span, right span, before bool) *span {
	var earlier, later *span
	for i := range kinds {
		token := &kinds[i]
		if token.to <= right.from {
			earlier = token
		} else if token.from >= right.to && later == nil {
			later = token
		}
	}
	switch {
	case earlier == nil:
		return later
	case later == nil || before:
		return earlier
	case gap(*later, right) < gap(*earlier, right):
		return later
	}
	return earlier
}

func gap(a, b span) int {
	switch {
	case a.to <= b.from:
		return b.from - a.to
	case b.to <= a.from:
		return a.from - b.to
	}
	return 0
}

func said(item, text string) bool {
	return slices.ContainsFunc(parseItem(item), func(a alternative) bool { return a.in(text) })
}

func otherKeys(only []string, text string) []string {
	projects := map[string]bool{}
	for _, key := range only {
		project, _, _ := strings.Cut(strings.ToLower(key), "-")
		projects[project] = true
	}
	var others []string
	for _, token := range tokens(text) {
		key := text[token.from:token.to]
		project, _, _ := strings.Cut(key, "-")
		if token.kind != kindKey || !projects[project] || slices.ContainsFunc(only, func(want string) bool { return strings.EqualFold(want, key) }) {
			continue
		}
		if upper := strings.ToUpper(key); !slices.Contains(others, upper) {
			others = append(others, upper)
		}
	}
	return others
}
