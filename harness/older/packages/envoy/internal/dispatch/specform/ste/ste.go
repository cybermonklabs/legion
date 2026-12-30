package ste

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"math/bits"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

type Finding struct {
	Rule  string
	Match string
}

//go:embed rules.json
var rulesJSON []byte

type ruleData struct {
	MaxWords               int        `json:"max_words"`
	PhrasalVerbs           []string   `json:"phrasal_verbs"`
	MarketingAdjectives    []string   `json:"marketing_adjectives"`
	NominalizationVerbs    []string   `json:"nominalization_verbs"`
	NominalizationSuffixes []string   `json:"nominalization_suffixes"`
	SynonymGroups          [][]string `json:"synonym_groups"`
}

const spaceClass = `[\t\n\v\f\r \x{85}\x{a0}\x{1c}-\x{1f}\p{Z}]`

const wordClass = `[\p{L}\p{N}_]`

var (
	inlineCode    = regexp.MustCompile("`[^`]*`")
	listItemStart = regexp.MustCompile(`^( {0,3})([-*+]|[0-9]+[.)])( +)(.*)$`)
	tableRule     = regexp.MustCompile(`^:?-{3,}:?$`)
	rules         = compileRules(rulesJSON)
)

type compiled struct {
	maxWords       int
	phrasal        *regexp.Regexp
	marketing      *regexp.Regexp
	nominalization *regexp.Regexp
	synonyms       [][]*regexp.Regexp
	members        [][]string
	first          []int
	groups         []Verbs
}

type Verbs uint64

func compileRules(raw []byte) compiled {
	var data ruleData
	if err := json.Unmarshal(raw, &data); err != nil {
		panic(fmt.Sprintf("ste: rules.json: %v", err))
	}
	alternation := func(fragments []string) string {
		folded := make([]string, len(fragments))
		for index, fragment := range fragments {
			folded[index] = pythonFold(fragment)
		}
		return "(?:" + strings.Join(folded, "|") + ")"
	}
	rule := compiled{
		maxWords:  data.MaxWords,
		phrasal:   regexp.MustCompile("(?i)" + alternation(data.PhrasalVerbs)),
		marketing: regexp.MustCompile("(?i)" + alternation(data.MarketingAdjectives)),
		nominalization: regexp.MustCompile("(?i)" + alternation(data.NominalizationVerbs) +
			spaceClass + "+" + alternation([]string{"a", "an", "the"}) + spaceClass + "+" +
			wordClass + "+" + alternation(data.NominalizationSuffixes)),
	}
	for _, group := range data.SynonymGroups {
		patterns := make([]*regexp.Regexp, len(group))
		for index, base := range group {
			patterns[index] = regexp.MustCompile("(?i)" + pythonFold(regexp.QuoteMeta(base)) +
				alternation([]string{"s", "es", "ed", "d", "ing"}) + "?")
		}
		rule.first = append(rule.first, verbCount(rule.members))
		rule.synonyms = append(rule.synonyms, patterns)
		rule.members = append(rule.members, group)
		rule.groups = append(rule.groups, (Verbs(1)<<len(group)-1)<<rule.first[len(rule.first)-1])
	}
	if count := verbCount(rule.members); count > 64 {
		panic(fmt.Sprintf("ste: rules.json has %d members of synonym groups, and Verbs holds 64", count))
	}
	return rule
}

func verbCount(groups [][]string) int {
	count := 0
	for _, group := range groups {
		count += len(group)
	}
	return count
}

func pythonFold(pattern string) string {
	var out strings.Builder
	inClass := false
	for index := 0; index < len(pattern); index++ {
		char := pattern[index]
		switch {
		case char == '\\' && index+1 < len(pattern):
			out.WriteByte(char)
			index++
			out.WriteByte(pattern[index])
			continue
		case char == '[':
			inClass = true
		case char == ']':
			inClass = false
		case char == 'i' && !inClass:
			out.WriteString(`[i\x{131}\x{130}]`)
			continue
		}
		out.WriteByte(char)
	}
	return out.String()
}

func isSpace(r rune) bool {
	return unicode.IsSpace(r) || r >= 0x1c && r <= 0x1f
}

func spacePattern() *regexp.Regexp {
	return regexp.MustCompile("^" + spaceClass + "$")
}

func isWord(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsNumber(r) || r == '_'
}

func strip(s string) string {
	return strings.TrimFunc(s, isSpace)
}

func fields(s string) []string {
	return strings.FieldsFunc(s, isSpace)
}

var runes = utf8.RuneCountInString

func lineBreak(r rune) bool {
	switch r {
	case '\n', '\r', '\v', '\f', '\x1c', '\x1d', '\x1e', '\u0085', '\u2028', '\u2029':
		return true
	}
	return false
}

func splitLines(text string) (lines []string, starts []int) {
	start := 0
	for index := 0; index < len(text); {
		r, size := utf8.DecodeRuneInString(text[index:])
		if !lineBreak(r) {
			index += size
			continue
		}
		lines, starts = append(lines, text[start:index]), append(starts, start)
		index += size
		if r == '\r' && index < len(text) && text[index] == '\n' {
			index++
		}
		start = index
	}
	if start < len(text) {
		lines, starts = append(lines, text[start:]), append(starts, start)
	}
	return lines, starts
}

func wordBoundary(s string, at int) bool {
	before, after := false, false
	if at > 0 {
		r, _ := utf8.DecodeLastRuneInString(s[:at])
		before = isWord(r)
	}
	if at < len(s) {
		r, _ := utf8.DecodeRuneInString(s[at:])
		after = isWord(r)
	}
	return before != after
}

func boundedMatches(pattern *regexp.Regexp, line string, first bool) [][2]int {
	var spans [][2]int
	for at := 0; at < len(line); {
		found := pattern.FindStringIndex(line[at:])
		if found == nil {
			break
		}
		start, end := at+found[0], at+found[1]
		if end > start && wordBoundary(line, start) && wordBoundary(line, end) {
			spans = append(spans, [2]int{start, end})
			if first {
				break
			}
			at = end
			continue
		}
		_, size := utf8.DecodeRuneInString(line[start:])
		at = start + max(size, 1)
	}
	return spans
}

func sentencePieces(line string) []string {
	var pieces []string
	start := 0
	previous := rune(-1)
	for index := 0; index < len(line); {
		r, size := utf8.DecodeRuneInString(line[index:])
		if isSpace(r) && (previous == '.' || previous == '!' || previous == '?') {
			pieces = append(pieces, line[start:index])
			for index < len(line) {
				r, size = utf8.DecodeRuneInString(line[index:])
				if !isSpace(r) {
					break
				}
				index += size
			}
			start, previous = index, ' '
			continue
		}
		previous = r
		index += size
	}
	return append(pieces, line[start:])
}

type segment struct {
	text   string
	column int
	start  int
	cuts   [][]int
}

func splitTableRow(line string) ([]segment, bool) {
	leftTrimmed := strings.TrimLeftFunc(line, isSpace)
	leftByte, right := len(line)-len(leftTrimmed), len(strings.TrimRightFunc(line, isSpace))
	if leftByte >= right {
		return nil, false
	}
	content, left, at := line[leftByte:right], runes(line[:leftByte]), leftByte
	if !strings.Contains(content, "|") {
		return nil, false
	}
	if strings.HasPrefix(content, "|") {
		content = content[1:]
		left++
		at++
	}
	content = strings.TrimSuffix(content, "|")
	var raw []string
	from := 0
	for index := range len(content) {
		if content[index] == '|' && (index == 0 || content[index-1] != '\\') {
			raw = append(raw, content[from:index])
			from = index + 1
		}
	}
	raw = append(raw, content[from:])
	if len(raw) < 2 {
		return nil, false
	}
	cells := make([]segment, len(raw))
	column := left
	for index, cell := range raw {
		trimmed := strings.TrimLeftFunc(cell, isSpace)
		leading := runes(cell) - runes(trimmed)
		cells[index] = segment{text: strip(cell), column: column + leading, start: at + len(cell) - len(trimmed)}
		column += runes(cell) + 1
		at += len(cell) + 1
	}
	return cells, true
}

func tableCells(lines []string) map[int][]segment {
	cells := map[int][]segment{}
	for index := 1; index < len(lines); {
		separator, isRow := splitTableRow(lines[index])
		header, headerIsRow := splitTableRow(lines[index-1])
		if !isRow || !headerIsRow || len(separator) != len(header) || !allRules(separator) {
			index++
			continue
		}
		cells[index-1] = header
		cells[index] = []segment{}
		for index++; index < len(lines); index++ {
			row, ok := splitTableRow(lines[index])
			if !ok || len(row) != len(separator) {
				break
			}
			cells[index] = row
		}
	}
	return cells
}

func allRules(cells []segment) bool {
	for _, cell := range cells {
		if !tableRule.MatchString(cell.text) {
			return false
		}
	}
	return true
}

func isFence(stripped string) bool {
	return strings.HasPrefix(stripped, "```") || strings.HasPrefix(stripped, "~~~")
}

func NoFences(text string) string {
	var written []byte
	lines, starts := splitLines(text)
	for index, line := range lines {
		start := starts[index]
		for {
			if written != nil {
				line = string(written[start : start+len(line)])
			}
			rest := strings.TrimLeftFunc(line, isSpace)
			if !isFence(rest) {
				break
			}
			if written == nil {
				written = []byte(text)
			}
			mark := rest[0]
			at := len(line) - len(rest)
			run := len(rest) - len(strings.TrimLeft(rest, rest[:1]))
			end := at + run
			if after := strings.IndexFunc(line[end:], func(r rune) bool { return isSpace(r) || r == rune(mark) }); after >= 0 {
				end += after
			} else {
				end = len(line)
			}
			blank(written[start+at : start+end])
			for search := end; search < len(line); {
				next := strings.IndexByte(line[search:], mark)
				if next < 0 {
					break
				}
				search += next
				closing := len(line[search:]) - len(strings.TrimLeft(line[search:], rest[:1]))
				if closing == run {
					blank(written[start+search : start+search+closing])
					break
				}
				search += closing
			}
		}
	}
	if written == nil {
		return text
	}
	return string(written)
}

func blank(b []byte) {
	for index := range b {
		b[index] = ' '
	}
}

func eachSegment(lines []string, starts []int, fences bool, visit func(line int, from segment, text string)) {
	tables := tableCells(lines)
	inFence := false
	for index, raw := range lines {
		if fences && isFence(strip(raw)) {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		segments, ok := tables[index]
		if !ok {
			segments = []segment{{text: raw}}
		}
		for _, from := range segments {
			from.start += starts[index]
			from.cuts = inlineCode.FindAllStringIndex(from.text, -1)
			visit(index+1, from, withoutCuts(from.text, from.cuts))
		}
	}
}

func withoutCuts(text string, cuts [][]int) string {
	if len(cuts) == 0 {
		return text
	}
	var kept strings.Builder
	from := 0
	for _, cut := range cuts {
		kept.WriteString(text[from:cut[0]])
		from = cut[1]
	}
	kept.WriteString(text[from:])
	return kept.String()
}

type Word struct {
	Text       string
	Start, End int
}

func Words(text string) [][]Word {
	var pieces [][]Word
	lines, starts := splitLines(text)
	eachSegment(lines, starts, false, func(_ int, from segment, kept string) {
		var words []Word
		cut, removed := 0, 0
		at := func(offset int) int {
			for cut < len(from.cuts) && from.cuts[cut][0] <= offset+removed {
				removed += from.cuts[cut][1] - from.cuts[cut][0]
				cut++
			}
			return from.start + offset + removed
		}
		start := -1
		for index, char := range kept {
			switch space := isSpace(char); {
			case !space && start < 0:
				start = index
			case space && start >= 0:
				words = append(words, Word{Text: kept[start:index], Start: at(start), End: at(index-1) + 1})
				start = -1
			}
		}
		if start >= 0 {
			words = append(words, Word{Text: kept[start:], Start: at(start), End: at(len(kept)-1) + 1})
		}
		if len(words) > 0 {
			pieces = append(pieces, words)
		}
	})
	return pieces
}

type located struct {
	line, column int
	Finding
}

type columns struct {
	text           string
	start          int
	offset, counts int
}

func (c *columns) at(offset int) int {
	if offset < c.offset {
		c.offset, c.counts = 0, 0
	}
	c.counts += runes(c.text[c.offset:offset])
	c.offset = offset
	return c.start + c.counts + 1
}

func Lint(text string) []Finding {
	findings, _ := lint(text, true)
	return findings
}

func LintVerbs(text string) ([]Finding, Verbs) {
	return lint(text, false)
}

func lint(text string, fences bool) ([]Finding, Verbs) {
	lines, starts := splitLines(text)
	var found []located
	add := func(line, column int, rule, match string) {
		found = append(found, located{line: line, column: column, Finding: Finding{Rule: rule, Match: match}})
	}
	seen := map[[2]int]bool{}
	var hits []hit
	eachSegment(lines, starts, fences, func(line int, from segment, text string) {
		column := columns{text: text, start: from.column}
		for index, char := range text {
			if char == ';' {
				add(line, column.at(index), "semicolon", ";")
			}
		}
		for _, rule := range []struct {
			name    string
			pattern *regexp.Regexp
		}{{"phrasal-verb", rules.phrasal}, {"marketing-adjective", rules.marketing}, {"nominalization", rules.nominalization}} {
			for _, span := range boundedMatches(rule.pattern, text, false) {
				add(line, column.at(span[0]), rule.name, text[span[0]:span[1]])
			}
		}
		hits = append(hits, firstHits(text, line, &column, seen)...)
		for _, piece := range sentencePieces(text) {
			if words := len(fields(piece)); words > rules.maxWords {
				add(line, from.column+1, "long-sentence", fmt.Sprintf("%d words", words))
			}
		}
	})
	var verbs Verbs
	present := make([][]hit, len(rules.synonyms))
	for _, place := range hits {
		present[place.Group] = append(present[place.Group], place)
		verbs |= place.verb()
	}
	for _, each := range present {
		sort.Slice(each, func(a, b int) bool { return each[a].less(each[b]) })
		for index := 1; index < len(each); index++ {
			add(each[index].Line, each[index].Column, "synonym-rotation", each[index].Match)
		}
	}
	found = append(found, danglingConjunctions(lines, fences)...)
	sort.SliceStable(found, func(a, b int) bool {
		if found[a].line != found[b].line {
			return found[a].line < found[b].line
		}
		return found[a].column < found[b].column
	})
	findings := make([]Finding, len(found))
	for index, finding := range found {
		findings[index] = finding.Finding
	}
	return findings, verbs
}

type hit struct {
	Group, Member, Line, Column int
	Match                       string
}

func (h hit) less(other hit) bool {
	if h.Line != other.Line {
		return h.Line < other.Line
	}
	if h.Column != other.Column {
		return h.Column < other.Column
	}
	return h.Match < other.Match
}

func firstHits(kept string, line int, column *columns, seen map[[2]int]bool) []hit {
	type first struct {
		member [2]int
		span   [2]int
	}
	var firsts []first
	for group, members := range rules.synonyms {
		for member, pattern := range members {
			if seen[[2]int{group, member}] {
				continue
			}
			if spans := boundedMatches(pattern, kept, true); len(spans) > 0 {
				firsts = append(firsts, first{[2]int{group, member}, spans[0]})
			}
		}
	}
	sort.Slice(firsts, func(a, b int) bool { return firsts[a].span[0] < firsts[b].span[0] })
	hits := make([]hit, len(firsts))
	for index, found := range firsts {
		seen[found.member] = true
		hits[index] = hit{Group: found.member[0], Member: found.member[1], Line: line,
			Column: column.at(found.span[0]), Match: kept[found.span[0]:found.span[1]]}
	}
	return hits
}

func (h hit) verb() Verbs {
	return 1 << (rules.first[h.Group] + h.Member)
}

func Rotations(own Verbs, held []Verbs) Verbs {
	all := own
	for _, each := range held {
		all |= each
	}
	rotated := all.Rotated() & (own ^ all).Groups()
	for _, each := range held {
		rotated &= (each ^ all).Groups()
	}
	return rotated
}

func (v Verbs) Rotated() Verbs {
	var rotated Verbs
	for _, group := range rules.groups {
		if used := v & group; bits.OnesCount64(uint64(used)) > 1 {
			rotated |= used
		}
	}
	return rotated
}

func (v Verbs) Groups() Verbs {
	var all Verbs
	for _, group := range rules.groups {
		if v&group != 0 {
			all |= group
		}
	}
	return all
}

func (v Verbs) Words() [][]string {
	var words [][]string
	for group, members := range rules.members {
		var used []string
		for member, word := range members {
			if v&(1<<(rules.first[group]+member)) != 0 {
				used = append(used, word)
			}
		}
		if used != nil {
			words = append(words, used)
		}
	}
	return words
}

func conjunctionEnd(s string) int {
	trimmed := strings.TrimRightFunc(s, isSpace)
	for _, word := range []string{"and", "or"} {
		start := len(trimmed) - len(word)
		if start < 0 || !strings.EqualFold(asciiOnly(trimmed[start:]), word) {
			continue
		}
		if !wordBoundary(trimmed, start) {
			continue
		}
		return runes(trimmed[:start])
	}
	return -1
}

func asciiOnly(s string) string {
	for index := range len(s) {
		if s[index] >= utf8.RuneSelf {
			return ""
		}
	}
	return s
}

func listContinuation(line string, contentIndent int) bool {
	if strip(line) == "" {
		return true
	}
	if listItemStart.MatchString(line) {
		return false
	}
	return len(line)-len(strings.TrimLeft(line, " ")) >= contentIndent
}

type itemLine struct {
	index int
	text  string
}

func danglingConjunctions(lines []string, fences bool) []located {
	var found []located
	inFence := false
	for index := 0; index < len(lines); {
		line := lines[index]
		if fences && isFence(strip(line)) {
			inFence = !inFence
			index++
			continue
		}
		if inFence {
			index++
			continue
		}
		start := listItemStart.FindStringSubmatchIndex(line)
		if start == nil {
			index++
			continue
		}
		contentIndent := (start[3] - start[2]) + (start[5] - start[4]) + (start[7] - start[6])
		items := []itemLine{{index, line[start[8]:start[9]]}}
		next := index + 1
		itemFence := false
		for ; next < len(lines); next++ {
			candidate := lines[next]
			if fences && isFence(strip(candidate)) {
				itemFence = !itemFence
				continue
			}
			if itemFence {
				continue
			}
			if !listContinuation(candidate, contentIndent) {
				break
			}
			items = append(items, itemLine{next, candidate})
		}
		var last *itemLine
		for _, item := range items {
			if cleaned := strip(inlineCode.ReplaceAllString(item.text, " CODE ")); cleaned != "" {
				last = &itemLine{item.index, cleaned}
			}
		}
		if last != nil && conjunctionEnd(last.text) >= 0 {
			finding := located{line: last.index + 1, Finding: Finding{Rule: "dangling-conjunction", Match: last.text}}
			if last.index == index {
				finding.column = start[4] + 1
			} else {
				var raw string
				for _, item := range items {
					if item.index == last.index {
						raw = item.text
						break
					}
				}
				masked := inlineCode.ReplaceAllStringFunc(raw, func(code string) string {
					return strings.Repeat(" ", runes(code))
				})
				finding.column = 1
				if at := conjunctionEnd(masked); at >= 0 {
					finding.column = at + 1
				}
			}
			found = append(found, finding)
		}
		index = next
	}
	return found
}
