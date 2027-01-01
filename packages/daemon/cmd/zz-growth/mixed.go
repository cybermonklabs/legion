//go:build cgo

package main

import (
	"fmt"
	"go/ast"
	"go/token"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// A mixed string is one the release builds from its own text and the values of outside inputs. Its
// origin's text holds its parts in order, as encodeParts writes them: release text, and outside
// inputs with what each is and the place it comes from. A loose one is a join of a list whose
// order and length the check cannot tell: its parts come in any order and number. A place that
// reads a string reads the release text of a mixed one and lists its outside inputs, or refuses it:
// SQL that a call sends to PostgreSQL itself must be wholly release text.

// part is one part of a mixed string: release text, or an outside input, which text names.
type part struct {
	text    string
	outside bool
	pos     token.Pos
}

// maxParts bounds the parts of one mixed string, and maxSplits the strings one cut of a mixed
// string gives; past either the check refuses.
const (
	maxParts  = 32
	maxSplits = 64
)

func encodeParts(parts []part) string {
	var b strings.Builder
	for _, p := range parts {
		if p.outside {
			fmt.Fprintf(&b, "o%d,%d:%s", p.pos, len(p.text), p.text)
		} else {
			fmt.Fprintf(&b, "t%d:%s", len(p.text), p.text)
		}
	}
	return b.String()
}

func decodeParts(text string) []part {
	var parts []part
	for len(text) > 0 {
		kind := text[0]
		text = text[1:]
		pos := 0
		if kind == 'o' {
			comma := strings.IndexByte(text, ',')
			pos, _ = strconv.Atoi(text[:comma])
			text = text[comma+1:]
		}
		colon := strings.IndexByte(text, ':')
		n, _ := strconv.Atoi(text[:colon])
		parts = append(parts, part{text: text[colon+1 : colon+1+n], outside: kind == 'o', pos: token.Pos(pos)})
		text = text[colon+1+n:]
	}
	return parts
}

// outsideParts gives the outside inputs among parts, each once.
func outsideParts(parts []part) []part {
	var found []part
	for _, p := range parts {
		if p.outside && !slices.Contains(found, p) {
			found = append(found, p)
		}
	}
	return found
}

// unmixed gives what a reader that needs the whole text of a mixed string gets of it: an unknown
// for each outside input, as text the release builds around one has always read, and for a loose
// one the join of a list whose order the check cannot read.
func unmixed(o origin) originSet {
	if o.loose {
		return unknownAt("a join of a list the check cannot read in order", o.pos)
	}
	values := originSet{}
	for _, p := range outsideParts(decodeParts(o.text)) {
		values.add(unknownAt(p.text, p.pos))
	}
	return values
}

// mixedValue gives the string parts make, built at pos: release text when no outside input is
// among them, the outside input when it is all of the string, and otherwise a mixed string, with
// each run of release text one part and an outside input next to itself once. The parts of a loose
// string stay apart, each once, since they can come in any order.
func mixedValue(parts []part, loose bool, pos token.Pos) originSet {
	var merged []part
	size := 0
	for _, p := range parts {
		size += len(p.text)
		if !p.outside && p.text == "" {
			continue
		}
		if loose {
			if !slices.Contains(merged, p) {
				merged = append(merged, p)
			}
			continue
		}
		if n := len(merged); n > 0 {
			last := &merged[n-1]
			switch {
			case !p.outside && !last.outside:
				last.text += p.text
				continue
			case p.outside && *last == p:
				continue
			}
		}
		merged = append(merged, p)
	}
	outside := len(outsideParts(merged)) > 0
	switch {
	case size > maxText:
		return unknownAt(fmt.Sprintf("a string longer than %d bytes", maxText), pos)
	case len(merged) > maxParts:
		return unknownAt(fmt.Sprintf("a string the release builds from more than %d parts", maxParts), pos)
	case loose && !outside:
		return unknownAt("a join of a list the check cannot read in order", pos)
	case len(merged) == 0:
		return one(textAt("", pos))
	case len(merged) == 1 && !merged[0].outside:
		return one(textAt(merged[0].text, pos))
	case len(merged) == 1 && !loose:
		return one(origin{kind: outsideOrigin, text: merged[0].text, pos: merged[0].pos})
	}
	return one(origin{kind: mixedOrigin, text: encodeParts(merged), pos: pos, loose: loose})
}

// stringValue is a string the check reads as its parts; loose marks a join whose parts come in any
// order and number.
type stringValue struct {
	parts []part
	loose bool
}

// partsOf gives the parts of a string value: a string or an embedded file's text is release text,
// an outside input one outside part, and a mixed string its parts. False for any other value.
func (flow *goFlow) partsOf(o origin) (stringValue, bool) {
	switch o.kind {
	case textOrigin:
		return stringValue{parts: []part{{text: o.text}}}, true
	case fileOrigin:
		return stringValue{parts: []part{{text: flow.scope.data[o.text]}}}, true
	case outsideOrigin:
		return stringValue{parts: []part{{text: o.text, outside: true, pos: o.pos}}}, true
	case mixedOrigin:
		return stringValue{parts: decodeParts(o.text), loose: o.loose}, true
	}
	return stringValue{}, false
}

// stringsOf splits values into the distinct strings among them, each as its parts, and the rest,
// each of which a string cannot be built from, as textsOf gives it.
func (flow *goFlow) stringsOf(values originSet, pos token.Pos) ([]stringValue, originSet) {
	var found []stringValue
	seen := map[string]bool{}
	rest := originSet{}
	for _, o := range values.sorted() {
		value, ok := flow.partsOf(o)
		if !ok {
			_, more := flow.textsOf(one(o), pos, false)
			rest.add(more)
			continue
		}
		key := encodeParts(value.parts)
		if value.loose {
			key = "loose " + key
		}
		if !seen[key] {
			seen[key] = true
			found = append(found, value)
		}
	}
	return found, rest
}

// concat gives each string x + y gives: release text joined to release text, and a mixed string
// where an outside input gives a part of either side.
func (flow *goFlow) concat(x, y originSet, pos token.Pos) originSet {
	left, values := flow.stringsOf(x, pos)
	right, more := flow.stringsOf(y, pos)
	values.add(more)
	if len(left)*len(right) > maxStrings {
		values.add(unknownAt(fmt.Sprintf("a concatenation of more than %d strings", maxStrings), pos))
		return values
	}
	for _, l := range left {
		for _, r := range right {
			values.add(mixedValue(append(slices.Clone(l.parts), r.parts...), l.loose || r.loose, pos))
		}
	}
	return values
}

// formatArgs splits the values of a Sprintf argument into the strings and integers among them, an
// outside input or a mixed string as its parts, and the rest, each of which no string formats.
func (flow *goFlow) formatArgs(values originSet, pos token.Pos) ([]any, originSet) {
	plain := originSet{}
	var found []any
	for _, o := range values.sorted() {
		if o.kind == outsideOrigin || o.kind == mixedOrigin && !o.loose {
			value, _ := flow.partsOf(o)
			found = append(found, value.parts)
			continue
		}
		plain[o] = struct{}{}
	}
	texts, rest := flow.textsOf(plain, pos, true)
	return append(texts, found...), rest
}

// formatted gives what fmt.Sprintf gives for a format and arguments. An argument that holds an
// outside input is formatted by %s or %v alone, with no flag, width or precision, so that its text
// is the input's own; it is then a part of a mixed string.
func formatted(format string, args []any, pos token.Pos) originSet {
	var mixed []int
	for i, arg := range args {
		if _, ok := arg.([]part); ok {
			mixed = append(mixed, i)
		}
	}
	if len(mixed) == 0 {
		return one(textAt(fmt.Sprintf(format, args...), pos))
	}
	refused := unknownAt("a Sprintf call that formats an outside input other than by a plain %s or %v", pos)
	verbs, ok := formatVerbs(format)
	if !ok || strings.ContainsRune(format, 0) {
		return refused
	}
	plain := make([]any, len(args))
	for i, arg := range args {
		if _, ok := arg.([]part); !ok {
			if text, ok := arg.(string); ok && strings.ContainsRune(text, 0) {
				return refused
			}
			plain[i] = arg
			continue
		}
		if i >= len(verbs) || verbs[i] != "%s" && verbs[i] != "%v" {
			return refused
		}
		plain[i] = "\x00" + strconv.Itoa(i) + "\x00"
	}
	pieces := strings.Split(fmt.Sprintf(format, plain...), "\x00")
	if len(pieces) != 2*len(mixed)+1 {
		return refused
	}
	var parts []part
	for k, piece := range pieces {
		if k%2 == 0 {
			parts = append(parts, part{text: piece})
			continue
		}
		i, err := strconv.Atoi(piece)
		if err != nil || i >= len(args) {
			return refused
		}
		parts = append(parts, args[i].([]part)...)
	}
	return mixedValue(parts, false, pos)
}

// formatVerbs gives the verb of each argument a format reads, in order, false for a format that
// names an argument by its index or takes a width or precision from one.
func formatVerbs(format string) ([]string, bool) {
	var verbs []string
	for i := 0; i < len(format); i++ {
		if format[i] != '%' {
			continue
		}
		j := i + 1
		for j < len(format) && strings.IndexByte("+-# 0", format[j]) >= 0 {
			j++
		}
		for j < len(format) && (format[j] >= '0' && format[j] <= '9' || format[j] == '.') {
			j++
		}
		if j >= len(format) {
			break
		}
		switch format[j] {
		case '%':
			i = j
			continue
		case '[', '*':
			return nil, false
		}
		_, size := utf8.DecodeRuneInString(format[j:])
		verbs = append(verbs, format[i:j+size])
		i = j + size - 1
	}
	return verbs, true
}

// joinStrings gives the joins of each sequence of strings elements give, one for each element in
// order, with each separator.
func (flow *goFlow) joinStrings(elements []originSet, seps []any, pos token.Pos, values originSet) {
	sequences := [][]stringValue{{}}
	for _, element := range elements {
		strs, rest := flow.stringsOf(element, pos)
		values.add(rest)
		if len(sequences)*len(strs) > maxStrings {
			values.add(unknownAt(fmt.Sprintf("a join of more than %d lists of strings", maxStrings), pos))
			return
		}
		var next [][]stringValue
		for _, prefix := range sequences {
			for _, s := range strs {
				next = append(next, append(slices.Clone(prefix), s))
			}
		}
		sequences = next
	}
	for _, sequence := range sequences {
		for _, sep := range seps {
			var parts []part
			loose := false
			for i, s := range sequence {
				if i > 0 {
					parts = append(parts, part{text: sep.(string)})
				}
				parts = append(parts, s.parts...)
				loose = loose || s.loose
			}
			values.add(mixedValue(parts, loose, pos))
		}
	}
}

// looseJoin gives the join of a list whose elements the check knows but not their order or number:
// a loose string of the elements' parts and each separator. It declines, so that the join refuses,
// unless an outside input gives some element and each separator holds a byte that no name of an SQL
// client holds, so that no word of one element's text runs into another's.
func (flow *goFlow) looseJoin(members originSet, seps []any, pos token.Pos) (originSet, bool) {
	strs, rest := flow.stringsOf(members, pos)
	var parts []part
	for _, s := range strs {
		parts = append(parts, s.parts...)
	}
	if len(outsideParts(parts)) == 0 || len(seps) == 0 {
		return nil, false
	}
	for _, sep := range seps {
		if !strings.ContainsFunc(sep.(string), func(r rune) bool { return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_') }) {
			return nil, false
		}
		parts = append(parts, part{text: sep.(string)})
	}
	return union(rest, mixedValue(parts, true, pos)), true
}

// stringResults are the functions of strings whose string results stringResult gives: the number
// of their arguments, and of their results that are strings.
var stringResults = map[string][2]int{
	"TrimSpace": {1, 1}, "ToLower": {1, 1}, "ToUpper": {1, 1}, "TrimPrefix": {2, 1}, "TrimSuffix": {2, 1},
	"CutPrefix": {2, 1}, "CutSuffix": {2, 1}, "Cut": {2, 2}, "Trim": {2, 1}, "TrimLeft": {2, 1}, "TrimRight": {2, 1},
	"ReplaceAll": {3, 1},
}

// stringResult gives a string result of a function of strings: each string it gives for each string
// its first argument can be, each other argument release text. A part an outside input gives stays
// that input's: a part of it, or that part changed in case, is a value it gives. False for any
// other function or result.
func (flow *goFlow) stringResult(name string, call *ast.CallExpr, index int, env flowEnv) (originSet, bool) {
	shape, ok := stringResults[name]
	if !ok || len(call.Args) != shape[0] || call.Ellipsis.IsValid() || index >= shape[1] {
		return nil, false
	}
	why := "the result of strings." + name
	subjects, rest := flow.stringsOf(flow.eval(call.Args[0], env), call.Pos())
	values := originSet{}
	if len(rest) > 0 {
		values.add(unknownAt(why, call.Pos()))
	}
	others := [][]string{{}}
	for _, arg := range call.Args[1:] {
		texts, more := flow.textsOf(flow.eval(arg, env), arg.Pos(), false)
		if len(more) > 0 {
			values.add(unknownAt(why, call.Pos()))
		}
		var next [][]string
		for _, prefix := range others {
			for _, text := range texts {
				next = append(next, append(slices.Clone(prefix), text.(string)))
			}
		}
		others = next
	}
	if len(subjects)*len(others) > maxStrings {
		return union(values, unknownAt(why, call.Pos())), true
	}
	for _, s := range subjects {
		for _, args := range others {
			results, ok := applyString(name, index, s, args)
			if !ok {
				values.add(unknownAt(why, call.Pos()))
				continue
			}
			for _, r := range results {
				values.add(mixedValue(r.parts, r.loose, call.Pos()))
			}
		}
	}
	return values, true
}

// applyString gives the strings one function of strings gives for one string and other arguments.
func applyString(name string, index int, s stringValue, args []string) ([]stringValue, bool) {
	if name == "ToLower" || name == "ToUpper" {
		changed := stringValue{loose: s.loose}
		for _, p := range s.parts {
			if !p.outside {
				if name == "ToLower" {
					p.text = strings.ToLower(p.text)
				} else {
					p.text = strings.ToUpper(p.text)
				}
			}
			changed.parts = append(changed.parts, p)
		}
		return []stringValue{changed}, true
	}
	if s.loose {
		return nil, false
	}
	var found [][]part
	switch name {
	case "TrimSpace":
		for _, left := range trimLeft(s.parts, unicode.IsSpace) {
			found = append(found, trimRight(left, unicode.IsSpace)...)
		}
	case "Trim", "TrimLeft", "TrimRight":
		cut := func(r rune) bool { return strings.ContainsRune(args[0], r) }
		lefts := [][]part{s.parts}
		if name != "TrimRight" {
			lefts = trimLeft(s.parts, cut)
		}
		for _, left := range lefts {
			if name == "TrimLeft" {
				found = append(found, left)
				continue
			}
			found = append(found, trimRight(left, cut)...)
		}
	case "TrimPrefix", "CutPrefix":
		rests, certain := prefixRests(s.parts, args[0])
		found = rests
		if !certain {
			found = append(found, s.parts)
		}
	case "TrimSuffix", "CutSuffix":
		rests, certain := prefixRests(reversed(s.parts), reverse(args[0]))
		for _, rest := range rests {
			found = append(found, reversed(rest))
		}
		if !certain {
			found = append(found, s.parts)
		}
	case "Cut":
		splits, ok := firstSplits(s.parts, args[0])
		if !ok {
			return nil, false
		}
		for _, split := range splits {
			found = append(found, split[index])
		}
	case "ReplaceAll":
		if len(outsideParts(s.parts)) > 0 && len(args[0]) != 1 {
			return nil, false
		}
		var replaced []part
		for _, p := range s.parts {
			if !p.outside {
				p.text = strings.ReplaceAll(p.text, args[0], args[1])
			}
			replaced = append(replaced, p)
		}
		found = [][]part{replaced}
	}
	if len(found) > maxSplits {
		return nil, false
	}
	results := make([]stringValue, len(found))
	for i, parts := range found {
		results[i] = stringValue{parts: parts}
	}
	return results, true
}

// trimLeft gives each string parts can be with the leading runes for which cut holds removed: an
// outside input can begin with such runes, or hold only them.
func trimLeft(parts []part, cut func(rune) bool) [][]part {
	if len(parts) == 0 {
		return [][]part{nil}
	}
	if p := parts[0]; !p.outside {
		if text := strings.TrimLeftFunc(p.text, cut); text != "" {
			return [][]part{append([]part{{text: text}}, parts[1:]...)}
		}
		return trimLeft(parts[1:], cut)
	}
	return append([][]part{parts}, trimLeft(parts[1:], cut)...)
}

func trimRight(parts []part, cut func(rune) bool) [][]part {
	if len(parts) == 0 {
		return [][]part{nil}
	}
	last := len(parts) - 1
	if p := parts[last]; !p.outside {
		if text := strings.TrimRightFunc(p.text, cut); text != "" {
			return [][]part{append(slices.Clone(parts[:last]), part{text: text})}
		}
		return trimRight(parts[:last], cut)
	}
	return append([][]part{parts}, trimRight(parts[:last], cut)...)
}

// prefixRests gives each rest of parts after the prefix p, for each way the string can begin with
// p; certain says it begins with p whatever its outside inputs hold. An outside input can hold the
// rest of p and more, or a part of it and no more, p's rest following it.
func prefixRests(parts []part, p string) (rests [][]part, certain bool) {
	var walk func(i, off int, p string, sure bool)
	walk = func(i, off int, p string, sure bool) {
		if p == "" {
			rests = append(rests, partsFrom(parts, i, off))
			certain = certain || sure
			return
		}
		if i == len(parts) || len(rests) > maxSplits {
			return
		}
		pt := parts[i]
		if !pt.outside {
			text := pt.text[off:]
			switch {
			case len(p) <= len(text):
				if strings.HasPrefix(text, p) {
					walk(i, off+len(p), "", sure)
				}
			case strings.HasPrefix(p, text):
				walk(i+1, 0, p[len(text):], sure)
			}
			return
		}
		rests = append(rests, slices.Clone(parts[i:]))
		for k := 0; k <= len(p); k++ {
			walk(i+1, 0, p[k:], false)
		}
	}
	walk(0, 0, p, true)
	return dedupeParts(rests), certain
}

// partsFrom gives the parts from offset off of part i on.
func partsFrom(parts []part, i, off int) []part {
	if i >= len(parts) {
		return nil
	}
	first := parts[i]
	if !first.outside {
		first.text = first.text[off:]
	}
	return append([]part{first}, parts[i+1:]...)
}

// firstSplits gives the strings before and after the first sep in parts, for each place the first
// one can be, and the string and "" where it can hold none. False past maxSplits.
func firstSplits(parts []part, sep string) ([][2][]part, bool) {
	var splits [][2][]part
	add := func(before []part, afters [][]part) {
		for _, after := range afters {
			splits = append(splits, [2][]part{before, after})
		}
	}
	for i, p := range parts {
		if p.outside {
			// The separator can begin inside the input: wholly inside it, or with its rest after it.
			before := slices.Clone(parts[:i+1])
			add(before, [][]part{slices.Clone(parts[i:])})
			for k := 1; k < len(sep); k++ {
				rests, _ := prefixRests(parts[i+1:], sep[k:])
				add(before, rests)
			}
			continue
		}
		for j := 0; j < len(p.text); j++ {
			rests, certain := prefixRests(partsFrom(parts, i, j), sep)
			before := append(slices.Clone(parts[:i]), part{text: p.text[:j]})
			add(before, rests)
			if certain {
				return splits, len(splits) <= maxSplits
			}
		}
	}
	add(parts, [][]part{nil})
	return splits, len(splits) <= maxSplits
}

func reverse(text string) string {
	b := []byte(text)
	slices.Reverse(b)
	return string(b)
}

// reversed gives parts in reverse order with each text reversed byte by byte, so that a suffix reads
// as a prefix.
func reversed(parts []part) []part {
	out := make([]part, len(parts))
	for i, p := range parts {
		if !p.outside {
			p.text = reverse(p.text)
		}
		out[len(parts)-1-i] = p
	}
	return out
}

func dedupeParts(list [][]part) [][]part {
	seen := map[string]bool{}
	var out [][]part
	for _, parts := range list {
		if key := encodeParts(parts); !seen[key] {
			seen[key] = true
			out = append(out, parts)
		}
	}
	return out
}

// pathResult gives a result of path or path/filepath's Base, Dir or Clean: each one a string gives,
// and an outside input for an outside input, false for a mixed string.
func (flow *goFlow) pathResult(name string, call *ast.CallExpr, env flowEnv) originSet {
	why := "the result of path/filepath." + name
	values := originSet{}
	for _, o := range flow.eval(call.Args[0], env).sorted() {
		switch o.kind {
		case textOrigin:
			text := o.text
			switch name {
			case "Base":
				text = path.Base(text)
			case "Dir":
				text = path.Dir(text)
			case "Clean":
				text = path.Clean(text)
			}
			values[textAt(text, call.Pos())] = struct{}{}
		case outsideOrigin:
			values[o] = struct{}{}
		default:
			values.add(unknownAt(why, call.Pos()))
		}
	}
	return values
}

// shellParts reads a string a program takes as an argument: each word of its release text, and its
// outside inputs. A word that runs into an outside input is read as far as the release gives it.
func shellParts(o origin) (words []string, outside []part) {
	parts := []part{{text: o.text}}
	if o.kind == mixedOrigin {
		parts = decodeParts(o.text)
	}
	for _, p := range parts {
		if p.outside {
			outside = append(outside, p)
			continue
		}
		words = append(words, shellWords(p.text)...)
	}
	return words, outside
}

// joinedClients gives each SQL client whose name a word of a mixed string can be when an outside
// input runs into that word: release text that a word begins with after an outside input can end a
// client's name, text it ends with before one can begin it, and text between two can be inside it.
// Any word of a loose string can run into an outside input.
func joinedClients(o origin) []string {
	if o.kind != mixedOrigin {
		return nil
	}
	var found []string
	add := func(word string, fits func(string, string) bool) {
		for name := range sqlClients {
			if word != "" && fits(name, word) && !slices.Contains(found, name) {
				found = append(found, name)
			}
		}
	}
	parts := decodeParts(o.text)
	for i, p := range parts {
		words := shellWords(p.text)
		if p.outside || len(words) == 0 {
			continue
		}
		after := o.loose || i > 0 && parts[i-1].outside && strings.HasPrefix(p.text, words[0])
		last := words[len(words)-1]
		before := o.loose || i+1 < len(parts) && parts[i+1].outside && strings.HasSuffix(p.text, last) && !strings.HasSuffix(last, "/")
		switch {
		case o.loose:
			for _, word := range words {
				add(path.Base(word), strings.Contains)
			}
		case after && before && len(words) == 1:
			add(path.Base(words[0]), strings.Contains)
		default:
			if after {
				add(path.Base(words[0]), strings.HasSuffix)
			}
			if before {
				add(path.Base(words[len(words)-1]), strings.HasPrefix)
			}
		}
	}
	slices.Sort(found)
	return found
}

// mixedCommand says whether a mixed string an SQL client takes as an argument sends SQL the check
// cannot read: its release text begins with -c, --command, -f or --file, so that an outside input
// is part of a command or a script's name; or release text follows an outside input, which can be
// -c and make that text a command; or it is loose, so that its parts can come in that order.
func mixedCommand(o origin) bool {
	if o.loose {
		return true
	}
	parts := decodeParts(o.text)
	for i := 1; i < len(parts); i++ {
		if !parts[i].outside && parts[i-1].outside {
			return true
		}
	}
	if parts[0].outside {
		return false
	}
	text := parts[0].text
	return strings.HasPrefix(text, "--command") || strings.HasPrefix(text, "--file") ||
		(strings.HasPrefix(text, "-c") || strings.HasPrefix(text, "-f")) && !strings.HasPrefix(text, "--")
}

// isFileOption says whether a psql argument names a script file psql runs.
func isFileOption(text string) bool {
	return text == "-f" || text == "--file" || strings.HasPrefix(text, "--file=") || (strings.HasPrefix(text, "-f") && !strings.HasPrefix(text, "--"))
}

// decodeFirst gives the release text a string begins with: all of a string's, and the first part
// of a mixed string's when release text gives it; none for a loose one, whose parts come in any order.
func decodeFirst(o origin) string {
	switch {
	case o.kind == textOrigin:
		return o.text
	case o.kind != mixedOrigin || o.loose:
		return ""
	}
	if first := decodeParts(o.text)[0]; !first.outside {
		return first.text
	}
	return ""
}

// lastElement gives the last element of a path a mixed string makes: the release text's after its
// last slash; the outside input's when one ends the path; and when an outside input and release
// text with no slash make it, the outside input's, unless that text can end the name of an SQL
// client or a command wrapper, which the check then cannot tell apart. A loose string's last element
// is unknown.
func lastElement(o origin, pos token.Pos) originSet {
	unresolved := unknownAt("a path whose last element the check cannot resolve", pos)
	if o.loose {
		return unresolved
	}
	parts := decodeParts(o.text)
	last := parts[len(parts)-1]
	if last.outside {
		return one(origin{kind: outsideOrigin, text: last.text, pos: last.pos})
	}
	text := strings.TrimRight(last.text, "/")
	if i := strings.LastIndexByte(text, '/'); i >= 0 {
		element := text[i+1:]
		if element == "." || element == ".." {
			return unresolved
		}
		return one(origin{kind: baseOrigin, text: element, pos: pos})
	}
	if text == "." || text == ".." || len(parts) < 2 {
		return unresolved
	}
	var names []string
	for _, known := range []map[string]bool{sqlClients, commandWrappers} {
		for name := range known {
			if strings.HasSuffix(name, text) {
				names = append(names, name)
			}
		}
	}
	if len(names) > 0 {
		slices.Sort(names)
		return unknownAt(fmt.Sprintf("a program whose name an outside input and the text %q make, which can be %s", text, strings.Join(names, " or ")), pos)
	}
	before := parts[len(parts)-2]
	return one(origin{kind: outsideOrigin, text: before.text, pos: before.pos})
}
