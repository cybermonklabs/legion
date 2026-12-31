package main

import (
	"go/scanner"
	"go/token"
	"strings"
	"unicode/utf8"
)

type lexToken struct {
	kind   byte
	text   string
	at     int
	end    int
	lit    span
	envoy  bool
	shell  bool
	nested bool
}

func stringToken(t span, open, from, to, end int, escapes bool, holes byte) lexToken {
	value, lit := decode(t, from, to, escapes, holes)
	return lexToken{kind: 's', text: value, at: t.at(open), end: t.at(max(open, end-1)) + 1, lit: lit, envoy: lit.s != "" || lit.pos != nil}
}

func lexGo(t span) []lexToken {
	var toks []lexToken
	fset := token.NewFileSet()
	file := fset.AddFile("", fset.Base(), len(t.s))
	var sc scanner.Scanner
	sc.Init(file, []byte(t.s), func(token.Position, string) {}, 0)
	for {
		at, tok, lit := sc.Scan()
		if tok == token.EOF {
			return toks
		}
		off := file.Offset(at)
		switch tok {
		case token.STRING:
			end := off + len(lit)
			if lit[0] == '`' {
				end = len(t.s)
				if k := strings.IndexByte(t.s[off+1:], '`'); k >= 0 {
					end = off + k + 2
				}
			}
			if end-off >= 2 {
				toks = append(toks, stringToken(t, off, off+1, end-1, end, lit[0] == '"', 0))
			}
		case token.LPAREN, token.LBRACK, token.LBRACE, token.RPAREN, token.RBRACK, token.RBRACE, token.COMMA, token.COLON:
			toks = append(toks, lexToken{kind: tok.String()[0], at: t.at(off), end: t.at(off) + 1})
		case token.ELLIPSIS:
			toks = append(toks, lexToken{kind: 'w', text: "...", at: t.at(off), end: t.at(off) + 3})
		case token.IDENT, token.INT, token.FLOAT:
			toks = append(toks, lexToken{kind: 'w', text: lit, at: t.at(off), end: t.at(off) + len(lit)})
		case token.SEMICOLON:
		default:
			toks = append(toks, lexToken{kind: 'o', text: tok.String(), at: t.at(off), end: t.at(off) + 1})
		}
	}
}

type jsLexer struct {
	t      span
	s      string
	json   bool
	toks   []lexToken
	nested int
}

func lexJS(t span, json bool) []lexToken {
	lx := &jsLexer{t: t, s: t.s, json: json}
	lx.run(0, false)
	return lx.toks
}

func identByte(c byte) bool {
	return c == '_' || c == '$' || ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') || ('0' <= c && c <= '9') || c >= utf8.RuneSelf
}

func (lx *jsLexer) emit(tk lexToken) {
	tk.nested = lx.nested > 0
	lx.toks = append(lx.toks, tk)
}

func (lx *jsLexer) last() *lexToken {
	for k := len(lx.toks) - 1; k >= 0; k-- {
		if lx.toks[k].nested == (lx.nested > 0) {
			return &lx.toks[k]
		}
	}
	return nil
}

var regexKeywords = map[string]bool{"return": true, "typeof": true, "instanceof": true, "in": true, "of": true, "new": true, "delete": true, "void": true, "throw": true, "case": true, "do": true, "else": true, "yield": true, "await": true}

func (lx *jsLexer) regexAllowed() bool {
	p := lx.last()
	return p == nil || strings.IndexByte("(,=:[!&|?{};o", p.kind) >= 0 || (p.kind == 'w' && regexKeywords[p.text])
}

func (lx *jsLexer) run(i int, untilBrace bool) int {
	s := lx.s
	depth := 0
	for i < len(s) {
		c := s[i]
		switch {
		case c == ' ' || c == '\t' || c == '\r' || c == '\n':
			i++
		case c == '/' && strings.HasPrefix(s[i+1:], "/"):
			for i < len(s) && s[i] != '\n' {
				i++
			}
		case c == '/' && strings.HasPrefix(s[i+1:], "*"):
			if j := strings.Index(s[i+2:], "*/"); j >= 0 {
				i += j + 4
			} else {
				i = len(s)
			}
		case c == '/' && !lx.json && lx.regexAllowed():
			i = lx.regex(i)
		case c == '"' || c == '\'':
			j := i + 1
			for j < len(s) && s[j] != c && s[j] != '\n' {
				if s[j] == '\\' {
					j++
				}
				j++
			}
			j = min(j, len(s))
			end := min(len(s), j+1)
			if j < len(s) && s[j] == '\n' {
				end = j
			}
			lx.emit(stringToken(lx.t, i, i+1, j, end, true, 0))
			i = end
		case c == '`' && !lx.json:
			i = lx.template(i)
		case c == '{':
			depth++
			lx.emit(lexToken{kind: '{', at: lx.t.at(i), end: lx.t.at(i) + 1})
			i++
		case c == '}':
			if untilBrace && depth == 0 {
				return i + 1
			}
			depth--
			lx.emit(lexToken{kind: '}', at: lx.t.at(i), end: lx.t.at(i) + 1})
			i++
		case strings.IndexByte("()[],:;", c) >= 0:
			lx.emit(lexToken{kind: c, at: lx.t.at(i), end: lx.t.at(i) + 1})
			i++
		case c == '=' && i+1 < len(s) && (s[i+1] == '=' || s[i+1] == '>'):
			lx.emit(lexToken{kind: 'o', text: "==", at: lx.t.at(i), end: lx.t.at(i) + 2})
			i += 2
		case c == '=':
			lx.emit(lexToken{kind: '=', at: lx.t.at(i), end: lx.t.at(i) + 1})
			i++
		case strings.HasPrefix(s[i:], "..."):
			lx.emit(lexToken{kind: 'w', text: "...", at: lx.t.at(i), end: lx.t.at(i) + 3})
			i += 3
		case identByte(c):
			j := i
			for j < len(s) && identByte(s[j]) {
				j++
			}
			lx.emit(lexToken{kind: 'w', text: s[i:j], at: lx.t.at(i), end: lx.t.at(j-1) + 1})
			i = j
		default:
			lx.emit(lexToken{kind: 'o', text: s[i : i+1], at: lx.t.at(i), end: lx.t.at(i) + 1})
			i++
		}
	}
	return i
}

func (lx *jsLexer) regex(i int) int {
	s := lx.s
	class := false
	for j := i + 1; j < len(s); j++ {
		switch s[j] {
		case '\\':
			j++
		case '\n':
			lx.emit(lexToken{kind: 'o', text: "/", at: lx.t.at(i), end: lx.t.at(i) + 1})
			return i + 1
		case '[':
			class = true
		case ']':
			class = false
		case '/':
			if !class {
				j++
				for j < len(s) && identByte(s[j]) {
					j++
				}
				lx.emit(lexToken{kind: 'w', text: "/regex/", at: lx.t.at(i), end: lx.t.at(j-1) + 1})
				return j
			}
		}
	}
	lx.emit(lexToken{kind: 'o', text: "/", at: lx.t.at(i), end: lx.t.at(i) + 1})
	return i + 1
}

func (lx *jsLexer) template(i int) int {
	s := lx.s
	tagged := false
	if p := lx.last(); p != nil && p.kind == 'w' && p.text == "$" {
		tagged = true
	}
	j := i + 1
	for j < len(s) && s[j] != '`' {
		switch {
		case s[j] == '\\':
			j += 2
		case s[j] == '$' && strings.HasPrefix(s[j+1:], "{"):
			lx.nested++
			j = lx.run(j+2, true)
			lx.nested--
		default:
			j++
		}
	}
	j = min(j, len(s))
	tk := stringToken(lx.t, i, i+1, j, min(len(s), j+1), true, '$')
	tk.shell = tagged
	lx.emit(tk)
	return min(len(s), j+1)
}

var pythonPrefixes = map[string]bool{"r": true, "u": true, "b": true, "f": true, "br": true, "rb": true, "fr": true, "rf": true}

func lexPython(t span) []lexToken {
	s := t.s
	var toks []lexToken
	put := func(kind byte, text string, i, n int) {
		toks = append(toks, lexToken{kind: kind, text: text, at: t.at(i), end: t.at(i+n-1) + 1})
	}
	str := func(open, i int, prefix string) int {
		q := s[i]
		triple := strings.HasPrefix(s[i:], strings.Repeat(string(q), 3))
		from := i + 1
		if triple {
			from = i + 3
		}
		j := from
		for j < len(s) {
			if s[j] == '\\' {
				j += 2
				continue
			}
			if triple && strings.HasPrefix(s[j:], strings.Repeat(string(q), 3)) {
				break
			}
			if !triple && (s[j] == q || s[j] == '\n') {
				break
			}
			j++
		}
		j = min(j, len(s))
		end := j
		switch {
		case triple && j < len(s):
			end = j + 3
		case !triple && j < len(s) && s[j] == q:
			end = j + 1
		}
		var holes byte
		if strings.Contains(prefix, "f") {
			holes = '{'
		}
		toks = append(toks, stringToken(t, open, from, j, end, !strings.Contains(prefix, "r"), holes))
		return end
	}
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == ' ' || c == '\t' || c == '\r' || c == '\n':
			i++
		case c == '#':
			for i < len(s) && s[i] != '\n' {
				i++
			}
		case c == '\\' && strings.HasPrefix(s[i+1:], "\n"):
			i += 2
		case c == '"' || c == '\'':
			i = str(i, i, "")
		case c == '_' || ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') || c >= utf8.RuneSelf:
			j := i
			for j < len(s) && (identByte(s[j]) && s[j] != '$') {
				j++
			}
			if j < len(s) && (s[j] == '"' || s[j] == '\'') && pythonPrefixes[strings.ToLower(s[i:j])] {
				i = str(i, j, strings.ToLower(s[i:j]))
				continue
			}
			put('w', s[i:j], i, j-i)
			i = j
		case strings.IndexByte("()[]{},:;", c) >= 0:
			put(c, "", i, 1)
			i++
		case c == '=' && strings.HasPrefix(s[i+1:], "="):
			put('o', "==", i, 2)
			i += 2
		case c == '=':
			put('=', "", i, 1)
			i++
		case '0' <= c && c <= '9':
			j := i
			for j < len(s) && identByte(s[j]) {
				j++
			}
			put('w', s[i:j], i, j-i)
			i = j
		default:
			put('o', s[i:i+1], i, 1)
			i++
		}
	}
	return toks
}

type frame struct {
	open, close int
	kind        byte
	elems       [][2]int
	start       int
	direct, any bool
}

type tokenReader struct {
	r        *reader
	toks     []lexToken
	byClose  map[int]*frame
	literals bool
}

func closerOf(open byte) byte {
	switch open {
	case '(':
		return ')'
	case '[':
		return ']'
	}
	return '}'
}

func (r *reader) tokens(toks []lexToken, literals bool) {
	x := &tokenReader{r: r, toks: toks, byClose: map[int]*frame{}, literals: literals}
	var stack []*frame
	var top []int
	for i := range toks {
		if !toks[i].nested {
			top = append(top, i)
		}
	}
	for _, i := range top {
		tk := toks[i]
		switch tk.kind {
		case '(', '[', '{':
			stack = append(stack, &frame{open: i, kind: tk.kind, start: i + 1})
		case ')', ']', '}':
			k := len(stack) - 1
			for k >= 0 && closerOf(stack[k].kind) != tk.kind {
				k--
			}
			if k < 0 {
				continue
			}
			f := stack[k]
			stack = stack[:k]
			if f.start < i {
				f.elems = append(f.elems, [2]int{f.start, i})
			}
			f.close = i
			x.byClose[i] = f
			f.any = f.any || f.direct
			if k > 0 && f.direct {
				stack[k-1].any = true
			}
			if f.any {
				x.evaluate(f)
			}
		case ',':
			if n := len(stack); n > 0 {
				stack[n-1].elems = append(stack[n-1].elems, [2]int{stack[n-1].start, i})
				stack[n-1].start = i + 1
			}
		case 's':
			if n := len(stack); n > 0 && tk.envoy {
				stack[n-1].direct = true
			}
		}
	}
	if !literals {
		return
	}
	for i := range x.toks {
		tk := &x.toks[i]
		if tk.kind != 's' || !tk.envoy {
			continue
		}
		p := literalString
		if tk.shell {
			p = shellCommand
		}
		r.shell(tk.lit, p, 0)
		if v := strings.TrimSpace(tk.text); strings.HasPrefix(v, "{") || strings.HasPrefix(v, "[") {
			r.tokens(lexJS(tk.lit, true), false)
		}
	}
}

func (x *tokenReader) single(e [2]int) *lexToken {
	if e[1]-e[0] == 1 && x.toks[e[0]].kind == 's' {
		return &x.toks[e[0]]
	}
	return nil
}

func (x *tokenReader) uncast(e [2]int) [2]int {
	for k := e[0] + 1; k < e[1]; k++ {
		if tk := x.toks[k]; tk.kind == 'w' && (tk.text == "as" || tk.text == "satisfies") && strings.IndexByte("s]}", x.toks[k-1].kind) >= 0 {
			return [2]int{e[0], k}
		}
	}
	return e
}

func (x *tokenReader) list(e [2]int) *frame {
	last := x.toks[e[1]-1]
	if last.kind != ']' && last.kind != '}' {
		return nil
	}
	f := x.byClose[e[1]-1]
	if f == nil || f.open < e[0] || (f.kind == '{' && f.open == e[0]) {
		return nil
	}
	for k := e[0]; k < f.open; k++ {
		if tk := x.toks[k]; tk.kind != 'w' && tk.kind != '[' && tk.kind != ']' && tk.kind != 'o' {
			return nil
		}
	}
	return f
}

func keyedElem(toks []lexToken, e [2]int) bool {
	return e[1]-e[0] >= 3 && toks[e[0]+1].kind == ':' && (toks[e[0]].kind == 's' || toks[e[0]].kind == 'w')
}

func literalWord(tk *lexToken) word {
	at, end := tk.at+1, tk.end-1
	if tk.lit.pos != nil || tk.lit.s != "" {
		at, end = tk.lit.at(0), tk.lit.at(max(0, len(tk.lit.s)-1))+1
	}
	text := tk.text
	return word{text: text, opaque: opaqueText(text), assign: assignment.MatchString(text), at: at, end: end, source: tk.lit}
}

func (x *tokenReader) words(f *frame, splice bool) ([]word, []*lexToken, bool) {
	var ws []word
	var refs []*lexToken
	for k, e := range f.elems {
		if e[0] == e[1] {
			continue
		}
		e = x.uncast(e)
		first, last := x.toks[e[0]], x.toks[e[1]-1]
		if tk := x.single(e); tk != nil {
			ws = append(ws, literalWord(tk))
			refs = append(refs, tk)
			continue
		}
		if last.kind == 'w' && last.text == "..." && e[1]-1 > e[0] {
			if l := x.list([2]int{e[0], e[1] - 1}); l != nil {
				inner, innerRefs, _ := x.words(l, false)
				ws = append(ws, inner...)
				refs = append(refs, innerRefs...)
			}
			return ws, refs, true
		}
		if (first.kind == 'w' && first.text == "...") || (first.kind == 'o' && first.text == "*") || (last.kind == 'w' && last.text == "...") {
			return ws, refs, true
		}
		if l := x.list(e); l != nil && splice && k == 1 && len(ws) == 1 {
			inner, innerRefs, _ := x.words(l, false)
			ws = append(ws, inner...)
			refs = append(refs, innerRefs...)
			continue
		}
		if keyedElem(x.toks, e) {
			return nil, nil, false
		}
		if first.kind == '{' || (e[1]-e[0] >= 2 && x.toks[e[0]+1].kind == '=') {
			return ws, refs, true
		}
		ws = append(ws, word{text: first.text + "…", opaque: true, at: first.at, end: last.end})
		refs = append(refs, nil)
	}
	return ws, refs, true
}

func (x *tokenReader) evaluate(f *frame) {
	if f.kind == '{' {
		x.keyed(f)
	}
	ws, refs, ok := x.words(f, f.kind != '{')
	if !ok || len(ws) == 0 {
		return
	}
	for _, e := range f.elems {
		if e[1]-e[0] == 3 && x.toks[e[0]].text == "shell" && x.toks[e[0]+1].kind == '=' && x.toks[e[0]+2].text == "True" {
			for _, tk := range refs {
				if tk != nil {
					tk.shell = true
				}
			}
		}
	}
	start := 0
	if len(refs) > 1 && refs[0] == nil {
		start = 1
	}
	if refs[start] == nil {
		return
	}
	x.r.argv(ws[start:], argumentList, x.script(refs[start:]))
}

func (x *tokenReader) script(refs []*lexToken) func(int) bool {
	return func(script int) bool {
		switch tk := refs[script]; {
		case tk == nil:
			return false
		case x.literals:
			tk.shell = true
		case tk.envoy:
			x.r.shell(tk.lit, shellCommand, 1)
		}
		return true
	}
}

func (x *tokenReader) value(e [2]int) ([]word, []*lexToken, bool) {
	e = x.uncast(e)
	if tk := x.single(e); tk != nil {
		t := tk.lit
		if !tk.envoy {
			t = plainSpan(tk.text, tk.at+1)
		}
		ws := splitWords(t)
		return ws, make([]*lexToken, len(ws)), true
	}
	if l := x.list(e); l != nil {
		return x.words(l, false)
	}
	return nil, nil, false
}

func (x *tokenReader) keyed(f *frame) {
	values := map[string][2]int{}
	for _, e := range f.elems {
		if !keyedElem(x.toks, e) {
			continue
		}
		key := strings.ToLower(x.toks[e[0]].text)
		if key == "command" || key == "args" || key == "entrypoint" {
			values[key] = [2]int{e[0] + 2, e[1]}
		}
	}
	pair := func(a, b string) {
		first, ok1 := values[a]
		second, ok2 := values[b]
		if !ok1 || !ok2 {
			return
		}
		ws, refs, ok := x.value(first)
		rest, restRefs, ok2 := x.value(second)
		if ok && ok2 && len(ws) > 0 {
			x.r.argv(append(ws, rest...), commandObject, x.script(append(refs, restRefs...)))
		}
	}
	pair("command", "args")
	pair("entrypoint", "command")
	if e, ok := values["command"]; ok && len(values) == 1 {
		if tk := x.single(e); tk != nil && tk.envoy {
			x.r.argv(splitWords(tk.lit), argumentList, nil)
		}
	}
}
