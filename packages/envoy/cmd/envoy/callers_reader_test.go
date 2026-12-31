package main

import (
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	gmtext "github.com/yuin/goldmark/text"
	"gopkg.in/yaml.v3"
)

type place int

const (
	codeSpan place = iota + 1
	shellCommand
	literalString
	argumentList
)

func (p place) checksFirstWord() bool { return p == codeSpan || p == shellCommand }

type span struct {
	s    string
	pos  []int
	base int
}

func plainSpan(s string, base int) span { return span{s: s, base: base} }

func (t span) at(i int) int {
	switch {
	case t.pos == nil:
		return t.base + i
	case i < len(t.pos):
		return t.pos[i]
	case len(t.pos) == 0:
		return t.base
	}
	return t.pos[len(t.pos)-1] + 1
}

func (t span) sub(from, to int) span {
	if t.pos == nil {
		return span{s: t.s[from:to], base: t.base + from}
	}
	return span{s: t.s[from:to], pos: t.pos[from:to], base: t.at(from)}
}

func (t span) with(s string) span { return span{s: s, pos: t.pos, base: t.base} }

type spanBuilder struct {
	b   strings.Builder
	pos []int
}

func (sb *spanBuilder) add(s string, at int) {
	sb.b.WriteString(s)
	for range len(s) {
		sb.pos = append(sb.pos, at)
	}
}

func (sb *spanBuilder) span() span { return span{s: sb.b.String(), pos: sb.pos} }

type envoyCall struct {
	at, end int
	words   []word
	place   place
	retired bool
}

type reader struct{ calls []envoyCall }

func (r *reader) add(head word, rest []word, p place) {
	rest = slices.Clone(rest)
	if p == literalString {
		for k, w := range rest {
			if w.quoted || len(w.text) < 2 || w.text == ".." || !strings.ContainsRune(".,:!?", rune(w.text[len(w.text)-1])) {
				continue
			}
			rest[k].text = strings.TrimRight(w.text, ".,:!?")
			rest = rest[:k+1]
			if rest[k].text == "" {
				rest = rest[:k]
			}
			break
		}
	}
	r.calls = append(r.calls, envoyCall{at: head.at, end: head.end, words: rest, place: p, retired: retiredWord(head.text)})
}

func (r *reader) result() []envoyCall {
	sort.SliceStable(r.calls, func(i, j int) bool { return r.calls[i].at < r.calls[j].at })
	var kept []envoyCall
	for _, c := range r.calls {
		if n := len(kept); n > 0 && kept[n-1].at == c.at {
			if len(c.words) > len(kept[n-1].words) {
				kept[n-1] = c
			}
			continue
		}
		kept = append(kept, c)
	}
	return kept
}

func envoyWord(w word) bool { return w.text == "envoy" || strings.HasSuffix(w.text, "/envoy") }

func retiredWord(text string) bool {
	s := len(text) - len(retiredScript)
	return s >= 0 && text[s:] == retiredScript && (s == 0 || !boundaryByte(text[s-1], ".-"))
}

var wrappers = map[string][]string{
	"sudo":    {"-u", "-g", "-h", "-p", "-r", "-t", "-C", "-D", "-U", "-T", "-R", "--user", "--group", "--host", "--prompt", "--role", "--type", "--close-from", "--chdir", "--other-user", "--command-timeout", "--chroot"},
	"env":     {"-u", "-C", "-S", "--unset", "--chdir", "--split-string"},
	"exec":    {"-a"},
	"command": nil,
	"nohup":   nil,
	"time":    {"-f", "-o", "--format", "--output"},
	"timeout": {"-s", "-k", "--signal", "--kill-after"},
	"xargs":   {"-a", "-d", "-E", "-I", "-L", "-n", "-P", "-s", "--arg-file", "--delimiter", "--eof", "--replace", "--max-lines", "--max-args", "--max-procs", "--max-chars", "--process-slot-var"},
	"setsid":  nil,
	"nice":    {"-n", "--adjustment"},
	"stdbuf":  {"-i", "-o", "-e", "--input", "--output", "--error"},
}

var goRunValues = []string{"-C", "-asmflags", "-buildmode", "-compiler", "-coverpkg", "-covermode", "-exec", "-gccgoflags", "-gcflags", "-installsuffix", "-ldflags", "-mod", "-modfile", "-o", "-overlay", "-p", "-pgo", "-pkgdir", "-tags", "-toolexec"}

var shells = map[string]bool{"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true, "ash": true}

var assignment = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*\+?=`)

func skipOptions(ws []word, i int, values []string) int {
	for i < len(ws) {
		t := ws[i].text
		if t == "--" && !ws[i].quoted {
			return i + 1
		}
		if len(t) < 2 || t[0] != '-' || ws[i].opaque {
			return i
		}
		i++
		if !strings.Contains(t, "=") && slices.Contains(values, t) {
			i++
		}
	}
	return i
}

func skipAssignments(ws []word, i int) int {
	for i < len(ws) && ws[i].assign {
		i++
	}
	return i
}

func commandStart(ws []word) (head, rest, script int) {
	none := func() (int, int, int) { return -1, -1, -1 }
	i := skipAssignments(ws, 0)
	for i < len(ws) {
		w := ws[i]
		if envoyWord(w) {
			return i, i + 1, -1
		}
		if w.opaque {
			return none()
		}
		name := path.Base(w.text)
		values, wrapper := wrappers[name]
		next := ""
		if i+1 < len(ws) {
			next = ws[i+1].text
		}
		switch {
		case wrapper:
			if name == "command" && i+1 < len(ws) && (next == "-v" || next == "-V") {
				return none()
			}
			i = skipOptions(ws, i+1, values)
			if name == "env" || name == "sudo" {
				i = skipAssignments(ws, i)
			}
			if name == "timeout" {
				i++
			}
		case name == "kubectl":
			dash := slices.IndexFunc(ws[i+1:], func(w word) bool { return w.text == "--" && !w.quoted })
			if dash < 0 || !slices.ContainsFunc(ws[i+1:i+1+dash], func(w word) bool { return w.text == "exec" }) {
				return none()
			}
			i += dash + 2
		case name == "go" && next == "run":
			j := skipOptions(ws, i+2, goRunValues)
			if j < len(ws) && envoyPackage(ws[j].text) {
				return j, j + 1, -1
			}
			return none()
		case (name == "bazel" || name == "bazelisk") && next == "run":
			j := i + 2
			for j < len(ws) && strings.HasPrefix(ws[j].text, "-") {
				j++
			}
			if j >= len(ws) || !envoyTarget(ws[j].text) {
				return none()
			}
			r := j + 1
			if r < len(ws) && ws[r].text == "--" && !ws[r].quoted {
				r++
			}
			return j, r, -1
		case shells[name]:
			for j := i + 1; j < len(ws); j++ {
				t := ws[j].text
				if len(t) < 2 || (t[0] != '-' && t[0] != '+') {
					return none()
				}
				if t == "-o" || t == "+o" {
					j++
					continue
				}
				if t[0] == '-' && t[1] != '-' && strings.ContainsRune(t[1:], 'c') && j+1 < len(ws) {
					return -1, -1, j + 1
				}
			}
			return none()
		default:
			return none()
		}
	}
	return none()
}

func envoyPackage(p string) bool {
	p, _, _ = strings.Cut(p, "@")
	p = strings.TrimSuffix(p, "/")
	return strings.HasSuffix(p, "/envoy")
}

func envoyTarget(t string) bool {
	pkg, name, ok := strings.Cut(t, ":")
	if !ok {
		name = path.Base(pkg)
	}
	return name == "envoy"
}

type shellParse struct {
	r            *reader
	t            span
	s            string
	i            int
	p            place
	placeholders bool
	heredocs     []heredoc
	depth        int
}

type heredoc struct {
	delim string
	strip bool
}

var placeholder = regexp.MustCompile(`^<[A-Za-z][\w .-]{0,60}>`)

var printfVerb = regexp.MustCompile(`%(?:\[\d+\])?[-+# 0]*(?:\d+|\*)?(?:\.(?:\d+|\*))?[a-zA-Z]`)

func opaqueText(text string) bool {
	return (strings.ContainsAny(text, "${}(") && !strings.HasPrefix(text, "-")) || printfVerb.MatchString(text)
}

func (r *reader) shell(t span, p place, depth int) {
	if depth > 8 || !strings.Contains(t.s, "envoy") {
		return
	}
	sp := &shellParse{r: r, t: t, s: t.s, p: p, placeholders: p != shellCommand, depth: depth}
	sp.list(0)
}

func blank(c byte) bool { return c == ' ' || c == '\t' || c == '\r' }

func (sp *shellParse) list(closer byte) {
	var ws []word
	flush := func() {
		sp.command(ws)
		ws = nil
	}
	for sp.i < len(sp.s) {
		c := sp.s[sp.i]
		switch {
		case blank(c):
			sp.i++
		case c == '\\' && strings.HasPrefix(sp.s[sp.i+1:], "\n"):
			sp.i += 2
		case c == '\\' && strings.HasPrefix(sp.s[sp.i+1:], "\r\n"):
			sp.i += 3
		case c == '#':
			sp.lineEnd()
		case c == '\n':
			flush()
			sp.i++
			sp.skipHeredocs()
		case c == ';' || c == '&' || c == '|':
			flush()
			sp.i++
		case c == '(':
			flush()
			sp.i++
			sp.list(')')
		case c == ')':
			flush()
			sp.i++
			if closer == ')' {
				return
			}
		case c == '<' && sp.placeholders && placeholder.MatchString(sp.s[sp.i:min(len(sp.s), sp.i+64)]):
			m := placeholder.FindString(sp.s[sp.i:min(len(sp.s), sp.i+64)])
			ws = append(ws, word{text: m, opaque: true, at: sp.t.at(sp.i), end: sp.t.at(sp.i+len(m)-1) + 1})
			sp.i += len(m)
		case c == '<' || c == '>':
			if w, ok := sp.redirect(); ok {
				ws = append(ws, w)
			}
		case c >= '0' && c <= '9' && sp.fdRedirect():
			for sp.s[sp.i] >= '0' && sp.s[sp.i] <= '9' {
				sp.i++
			}
			if w, ok := sp.redirect(); ok {
				ws = append(ws, w)
			}
		default:
			ws = append(ws, sp.word())
		}
	}
	flush()
}

func (sp *shellParse) lineEnd() {
	if j := strings.IndexByte(sp.s[sp.i:], '\n'); j >= 0 {
		sp.i += j
	} else {
		sp.i = len(sp.s)
	}
}

func (sp *shellParse) fdRedirect() bool {
	j := sp.i
	for j < len(sp.s) && sp.s[j] >= '0' && sp.s[j] <= '9' {
		j++
	}
	return j < len(sp.s) && (sp.s[j] == '<' || sp.s[j] == '>') && (sp.i == 0 || blank(sp.s[sp.i-1]) || sp.s[sp.i-1] == '\n')
}

func (sp *shellParse) redirect() (word, bool) {
	s := sp.s
	start := sp.i
	if strings.HasPrefix(s[sp.i:], "<(") || strings.HasPrefix(s[sp.i:], ">(") {
		sp.i += 2
		sp.list(')')
		return word{text: s[start:sp.i], opaque: true, at: sp.t.at(start), end: sp.t.at(sp.i-1) + 1}, true
	}
	here := strings.HasPrefix(s[sp.i:], "<<") && !strings.HasPrefix(s[sp.i:], "<<<")
	strip := strings.HasPrefix(s[sp.i:], "<<-")
	for sp.i < len(s) && strings.IndexByte("<>&|-", s[sp.i]) >= 0 {
		sp.i++
	}
	for sp.i < len(s) && blank(s[sp.i]) {
		sp.i++
	}
	if sp.i >= len(s) || strings.IndexByte("\n;&|()<>", s[sp.i]) >= 0 {
		return word{}, false
	}
	target := sp.word()
	if here {
		sp.heredocs = append(sp.heredocs, heredoc{target.text, strip})
	}
	return word{}, false
}

func (sp *shellParse) skipHeredocs() {
	for _, h := range sp.heredocs {
		for sp.i < len(sp.s) {
			end := strings.IndexByte(sp.s[sp.i:], '\n')
			if end < 0 {
				end = len(sp.s) - sp.i
			}
			line := strings.TrimRight(sp.s[sp.i:sp.i+end], "\r")
			sp.i = min(len(sp.s), sp.i+end+1)
			if h.strip {
				line = strings.TrimLeft(line, "\t")
			}
			if line == h.delim {
				break
			}
		}
	}
	sp.heredocs = nil
}

func (sp *shellParse) word() word {
	var b strings.Builder
	var pos []int
	s := sp.s
	w := word{at: sp.t.at(sp.i)}
	name := true
	put := func(text string, at int) {
		b.WriteString(text)
		for range len(text) {
			pos = append(pos, sp.t.at(at))
		}
	}
	last := sp.i
loop:
	for sp.i < len(s) {
		c := s[sp.i]
		switch {
		case blank(c) || c == '\n' || strings.IndexByte(";&|<>)", c) >= 0:
			break loop
		case c == '(':
			if w.assign && name && strings.HasSuffix(b.String(), "=") {
				last = sp.i
				sp.array(strings.HasSuffix(b.String(), "+="))
				put(s[last:sp.i], last)
				name = false
				continue
			}
			break loop
		case c == '\'':
			w.quoted, name = true, false
			j := strings.IndexByte(s[sp.i+1:], '\'')
			if j < 0 {
				j = len(s) - sp.i - 1
			}
			for k := sp.i + 1; k < sp.i+1+j; k++ {
				put(s[k:k+1], k)
			}
			last = sp.i + j + 1
			sp.i = min(len(s), sp.i+j+2)
		case c == '"':
			w.quoted, name = true, false
			sp.i++
			for sp.i < len(s) && s[sp.i] != '"' {
				d := s[sp.i]
				switch {
				case d == '\\' && sp.i+1 < len(s) && strings.IndexByte("$`\"\\\n", s[sp.i+1]) >= 0:
					if s[sp.i+1] != '\n' {
						put(s[sp.i+1:sp.i+2], sp.i+1)
					}
					sp.i += 2
				case d == '$' || d == '`':
					from := sp.i
					if sp.expansion() {
						w.opaque = true
					}
					put(s[from:sp.i], from)
				default:
					put(s[sp.i:sp.i+1], sp.i)
					sp.i++
				}
			}
			last = sp.i
			sp.i = min(len(s), sp.i+1)
		case c == '\\':
			if strings.HasPrefix(s[sp.i+1:], "\n") || strings.HasPrefix(s[sp.i+1:], "\r\n") {
				sp.i += 2 + strings.Count(s[sp.i+1:min(len(s), sp.i+2)], "\r")
				continue
			}
			w.quoted, name = true, false
			if sp.i+1 < len(s) {
				put(s[sp.i+1:sp.i+2], sp.i+1)
			}
			last = sp.i + 1
			sp.i = min(len(s), sp.i+2)
		case c == '$' && strings.HasPrefix(s[sp.i:], "$'"):
			w.quoted, name = true, false
			j := sp.i + 2
			for j < len(s) && s[j] != '\'' {
				if s[j] == '\\' && j+1 < len(s) {
					n, text := escape(s, j+1, len(s))
					put(text, j)
					j = n
					continue
				}
				put(s[j:j+1], j)
				j++
			}
			last = j
			sp.i = min(len(s), j+1)
		case c == '$' || c == '`':
			from := sp.i
			if sp.expansion() {
				w.opaque = true
			}
			put(s[from:sp.i], from)
			last = sp.i - 1
			name = false
		default:
			if c == '=' && name && !w.assign && assignment.MatchString(b.String()+"=") {
				w.assign = true
			} else if !(c == '_' || c == '+' || ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') || ('0' <= c && c <= '9')) {
				name = false
			}
			put(s[sp.i:sp.i+1], sp.i)
			last = sp.i
			sp.i++
		}
	}
	w.text = b.String()
	w.end = sp.t.at(last) + 1
	if len(pos) > 0 {
		w.end = pos[len(pos)-1] + 1
	}
	if printfVerb.MatchString(w.text) || (strings.ContainsAny(w.text, "{}") && w.text != "{" && w.text != "}") {
		w.opaque = true
	}
	if strings.Contains(w.text, "envoy") {
		w.source = span{s: w.text, pos: pos}
	}
	return w
}

func (sp *shellParse) expansion() bool {
	s := sp.s
	start := sp.i
	switch {
	case s[sp.i] == '`':
		j := sp.i + 1
		for j < len(s) && s[j] != '`' {
			if s[j] == '\\' {
				j++
			}
			j++
		}
		j = min(j, len(s))
		sp.r.shell(sp.t.sub(sp.i+1, j), sp.p, sp.depth+1)
		sp.i = min(len(s), j+1)
	case strings.HasPrefix(s[sp.i:], "$(("):
		depth := 0
		for sp.i++; sp.i < len(s); {
			switch s[sp.i] {
			case '(':
				depth++
			case ')':
				depth--
			}
			sp.i++
			if depth == 0 {
				break
			}
		}
	case strings.HasPrefix(s[sp.i:], "$("):
		sp.i += 2
		sp.list(')')
	case strings.HasPrefix(s[sp.i:], "${"):
		sp.i = closeBrace(s, sp.i+2, len(s))
	case sp.i+1 < len(s) && (s[sp.i+1] == '_' || ('a' <= s[sp.i+1] && s[sp.i+1] <= 'z') || ('A' <= s[sp.i+1] && s[sp.i+1] <= 'Z')):
		sp.i++
		for sp.i < len(s) && (s[sp.i] == '_' || ('a' <= s[sp.i] && s[sp.i] <= 'z') || ('A' <= s[sp.i] && s[sp.i] <= 'Z') || ('0' <= s[sp.i] && s[sp.i] <= '9')) {
			sp.i++
		}
	case sp.i+1 < len(s) && strings.IndexByte("0123456789@*#?$!-", s[sp.i+1]) >= 0:
		sp.i += 2
	default:
		sp.i++
		return false
	}
	return sp.i > start
}

func (sp *shellParse) array(appended bool) {
	sp.i++
	var ws []word
	for sp.i < len(sp.s) && sp.s[sp.i] != ')' {
		c := sp.s[sp.i]
		switch {
		case blank(c) || c == '\n':
			sp.i++
		case c == '#':
			sp.lineEnd()
		case strings.IndexByte(";&|<>(", c) >= 0:
			sp.i++
		default:
			w := sp.word()
			w.assign = false
			ws = append(ws, w)
		}
	}
	sp.i = min(len(sp.s), sp.i+1)
	if !appended {
		sp.r.argv(ws, nil)
	}
}

var reservedWords = map[string]bool{"{": true, "}": true, "!": true, "if": true, "then": true, "elif": true, "else": true, "fi": true, "while": true, "until": true, "do": true, "done": true}

var notCommandWords = map[string]bool{"for": true, "case": true, "select": true, "esac": true}

func (sp *shellParse) command(ws []word) {
	for len(ws) > 0 && !ws[0].quoted {
		if reservedWords[ws[0].text] {
			ws = ws[1:]
		} else if ws[0].text == "function" && len(ws) > 1 {
			ws = ws[2:]
		} else {
			break
		}
	}
	if len(ws) == 0 || (!ws[0].quoted && notCommandWords[ws[0].text]) {
		return
	}
	head, rest, script := commandStart(ws)
	switch {
	case head >= 0:
		sp.r.add(ws[head], ws[rest:], sp.p)
	case script >= 0 && ws[script].source.s != "":
		sp.r.shell(ws[script].source, shellCommand, sp.depth+1)
	}
}

func (r *reader) argv(ws []word, scripts func(int)) {
	if len(ws) == 0 {
		return
	}
	head, rest, script := commandStart(ws)
	switch {
	case head >= 0:
		r.add(ws[head], ws[rest:], argumentList)
	case script >= 0 && scripts != nil:
		scripts(script)
	case script >= 0 && ws[script].source.s != "":
		r.shell(ws[script].source, shellCommand, 1)
	}
}

func splitWords(t span) []word {
	sp := &shellParse{r: &reader{}, t: t, s: t.s, p: argumentList}
	var ws []word
	for sp.i < len(sp.s) {
		if c := sp.s[sp.i]; blank(c) || c == '\n' || strings.IndexByte(";&|<>()", c) >= 0 {
			sp.i++
			continue
		}
		ws = append(ws, sp.word())
	}
	return ws
}

func closeBrace(s string, k, to int) int {
	depth := 1
	for k < to {
		switch c := s[k]; c {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return k + 1
			}
		case '"', '\'', '`':
			k++
			for k < to && s[k] != c {
				if s[k] == '\\' {
					k++
				}
				k++
			}
		}
		k++
	}
	return min(k, to)
}

func escape(s string, k, to int) (int, string) {
	hex := func(n int) (int, string) {
		if k+1+n > to {
			return k + 1, s[k : k+1]
		}
		v, err := strconv.ParseUint(s[k+1:k+1+n], 16, 32)
		if err != nil {
			return k + 1, s[k : k+1]
		}
		if n == 2 {
			return k + 3, string([]byte{byte(v)})
		}
		return k + 1 + n, string(rune(v))
	}
	switch c := s[k]; c {
	case 'n':
		return k + 1, "\n"
	case 't':
		return k + 1, "\t"
	case 'r':
		return k + 1, "\r"
	case 'a', 'b', 'f', 'v':
		return k + 1, " "
	case '\n':
		return k + 1, ""
	case '\r':
		if strings.HasPrefix(s[k+1:to], "\n") {
			return k + 2, ""
		}
		return k + 1, ""
	case 'x':
		return hex(2)
	case 'u':
		if strings.HasPrefix(s[k+1:to], "{") {
			if end := strings.IndexByte(s[k:to], '}'); end > 0 {
				if v, err := strconv.ParseUint(s[k+2:k+end], 16, 32); err == nil {
					return k + end + 1, string(rune(v))
				}
			}
			return k + 1, "u"
		}
		return hex(4)
	case 'U':
		return hex(8)
	}
	if c := s[k]; c >= utf8.RuneSelf {
		_, n := utf8.DecodeRuneInString(s[k:to])
		return k + n, s[k : k+n]
	}
	return k + 1, s[k : k+1]
}

func decode(t span, from, to int, escapes bool, holes byte) (string, span) {
	s := t.s
	raw := s[from:to]
	keep := strings.Contains(raw, "envoy")
	plain := !(escapes && strings.IndexByte(raw, '\\') >= 0) && !(holes == '$' && strings.Contains(raw, "${")) && !(holes == '{' && strings.ContainsAny(raw, "{}"))
	if plain {
		if keep {
			return raw, t.sub(from, to)
		}
		return raw, span{}
	}
	var sb spanBuilder
	for k := from; k < to; {
		c := s[k]
		switch {
		case c == '\\' && escapes && k+1 < to:
			n, text := escape(s, k+1, to)
			sb.add(text, t.at(k))
			k = n
		case holes == '$' && c == '$' && k+1 < to && s[k+1] == '{':
			sb.add("${_}", t.at(k))
			k = closeBrace(s, k+2, to)
		case holes == '{' && c == '{' && k+1 < to && s[k+1] == '{':
			sb.add("{", t.at(k))
			k += 2
		case holes == '{' && c == '{':
			sb.add("${_}", t.at(k))
			k = closeBrace(s, k+1, to)
		case holes == '{' && c == '}' && k+1 < to && s[k+1] == '}':
			sb.add("}", t.at(k))
			k += 2
		default:
			sb.add(s[k:k+1], t.at(k))
			k++
		}
	}
	out := sb.span()
	if !keep {
		return out.s, span{}
	}
	return out.s, out
}

func lineStarts(s string) []int {
	starts := []int{0}
	for i := range len(s) {
		if s[i] == '\n' {
			starts = append(starts, i+1)
		}
	}
	return starts
}

func (r *reader) yaml(t span) bool {
	lines := lineStarts(t.s)
	dec := yaml.NewDecoder(strings.NewReader(t.s))
	read := false
	for {
		var doc yaml.Node
		if err := dec.Decode(&doc); err != nil {
			return read
		}
		read = true
		r.yamlNode(t, lines, &doc)
	}
}

func (r *reader) yamlNode(t span, lines []int, n *yaml.Node) {
	switch n.Kind {
	case yaml.SequenceNode:
		var nodes []*yaml.Node
		envoy := false
		for _, c := range n.Content {
			if c.Kind != yaml.ScalarNode {
				break
			}
			nodes = append(nodes, c)
			envoy = envoy || strings.Contains(c.Value, "envoy")
		}
		if envoy {
			ws := make([]word, len(nodes))
			for k, c := range nodes {
				ws[k] = yamlWord(t, lines, c)
			}
			r.argv(ws, func(script int) { r.shell(yamlSpan(t, lines, nodes[script]), shellCommand, 1) })
		}
	case yaml.MappingNode:
		r.yamlKeyed(t, lines, n.Content)
		for k := 0; k+1 < len(n.Content); k += 2 {
			key, v := n.Content[k], n.Content[k+1]
			if key.Value == "run" && v.Kind == yaml.ScalarNode {
				r.shell(yamlSpan(t, lines, v), shellCommand, 0)
				continue
			}
			r.yamlNode(t, lines, v)
		}
		return
	case yaml.ScalarNode:
		if strings.Contains(n.Value, "`") && strings.Contains(n.Value, "envoy") {
			r.markdown(yamlSpan(t, lines, n))
		}
		return
	}
	for _, c := range n.Content {
		r.yamlNode(t, lines, c)
	}
}

func (r *reader) yamlKeyed(t span, lines []int, content []*yaml.Node) {
	values := map[string]*yaml.Node{}
	for k := 0; k+1 < len(content); k += 2 {
		switch key := content[k].Value; key {
		case "command", "args", "entrypoint":
			values[key] = content[k+1]
		}
	}
	read := func(n *yaml.Node) ([]word, bool) {
		switch n.Kind {
		case yaml.ScalarNode:
			return splitWords(yamlSpan(t, lines, n)), true
		case yaml.SequenceNode:
			var ws []word
			for _, c := range n.Content {
				if c.Kind != yaml.ScalarNode {
					return nil, false
				}
				ws = append(ws, yamlWord(t, lines, c))
			}
			return ws, true
		}
		return nil, false
	}
	pair := func(a, b string) {
		if values[a] == nil || values[b] == nil {
			return
		}
		ws, ok := read(values[a])
		rest, ok2 := read(values[b])
		if ok && ok2 && len(ws) > 0 {
			r.argv(append(ws, rest...), func(int) {})
		}
	}
	pair("command", "args")
	pair("entrypoint", "command")
	if c := values["command"]; c != nil && len(values) == 1 && c.Kind == yaml.ScalarNode && strings.Contains(c.Value, "envoy") {
		r.argv(splitWords(yamlSpan(t, lines, c)), func(int) {})
	}
}

func yamlStart(t span, lines []int, n *yaml.Node) int {
	if n.Line < 1 || n.Line > len(lines) {
		return 0
	}
	start := min(len(t.s), lines[n.Line-1]+n.Column-1)
	if n.Style == yaml.DoubleQuotedStyle || n.Style == yaml.SingleQuotedStyle {
		start = min(len(t.s), start+1)
	}
	return start
}

func yamlWord(t span, lines []int, n *yaml.Node) word {
	ys := yamlSpan(t, lines, n)
	text := n.Value
	return word{text: text, opaque: opaqueText(text), assign: assignment.MatchString(text), at: ys.at(0), end: ys.at(max(0, len(text)-1)) + 1, source: ys}
}

func constant(s string, at int) span {
	pos := make([]int, len(s))
	for k := range pos {
		pos[k] = at
	}
	return span{s: s, pos: pos, base: at}
}

func yamlSpan(t span, lines []int, n *yaml.Node) span {
	v := n.Value
	start := yamlStart(t, lines, n)
	if n.Style == yaml.LiteralStyle || n.Style == yaml.FoldedStyle {
		var sb spanBuilder
		for k, line := range strings.Split(v, "\n") {
			if k > 0 {
				sb.add("\n", sb.lastAt())
			}
			idx := n.Line + k
			if idx >= len(lines) {
				sb.add(line, t.at(len(t.s)))
				continue
			}
			end := len(t.s)
			if idx+1 < len(lines) {
				end = lines[idx+1] - 1
			}
			src := strings.TrimRight(t.s[lines[idx]:end], "\r")
			if strings.HasSuffix(src, line) {
				from := lines[idx] + len(src) - len(line)
				for j := range len(line) {
					sb.add(line[j:j+1], t.at(from+j))
				}
				continue
			}
			sb.add(line, t.at(lines[idx]))
		}
		return sb.span()
	}
	if start+len(v) <= len(t.s) && t.s[start:start+len(v)] == v {
		return t.sub(start, start+len(v))
	}
	return constant(v, t.at(start))
}

func (sb *spanBuilder) lastAt() int {
	if len(sb.pos) == 0 {
		return 0
	}
	return sb.pos[len(sb.pos)-1] + 1
}

func (r *reader) markdown(t span) {
	src := []byte(t.s)
	doc := goldmark.DefaultParser().Parse(gmtext.NewReader(src))
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch n := n.(type) {
		case *ast.CodeSpan:
			var sb spanBuilder
			for c := n.FirstChild(); c != nil; c = c.NextSibling() {
				if tx, ok := c.(*ast.Text); ok {
					for k := tx.Segment.Start; k < tx.Segment.Stop; k++ {
						ch := t.s[k : k+1]
						if ch == "\n" || ch == "\r" {
							ch = " "
						}
						sb.add(ch, t.at(k))
					}
				}
			}
			r.shell(sb.span(), codeSpan, 0)
			return ast.WalkSkipChildren, nil
		case *ast.FencedCodeBlock:
			var sb spanBuilder
			lines := n.Lines()
			for k := range lines.Len() {
				seg := lines.At(k)
				for j := seg.Start; j < seg.Stop; j++ {
					sb.add(t.s[j:j+1], t.at(j))
				}
			}
			r.fence(strings.ToLower(string(n.Language(src))), sb.span())
			return ast.WalkSkipChildren, nil
		}
		return ast.WalkContinue, nil
	})
}

var fenceReaders = map[string]string{
	"go": "go", "golang": "go",
	"ts": "js", "typescript": "js", "tsx": "js", "js": "js", "javascript": "js", "jsx": "js", "mjs": "js", "cjs": "js",
	"json": "json", "jsonc": "json", "json5": "json", "jsonl": "json",
	"py": "py", "python": "py", "python3": "py",
	"yaml": "yaml", "yml": "yaml",
	"dockerfile": "docker", "docker": "docker", "containerfile": "docker",
	"make": "make", "makefile": "make", "mk": "make",
}

var prompt = regexp.MustCompile(`(?m)^[ \t]*\$[ \t]`)

func (r *reader) fence(lang string, t span) {
	if !strings.Contains(t.s, "envoy") {
		return
	}
	if kind := fenceReaders[strings.Trim(lang, "{}.")]; kind != "" {
		r.file(kind, t)
		return
	}
	text := []byte(t.s)
	for _, m := range prompt.FindAllIndex(text, -1) {
		text[m[1]-2] = ' '
	}
	r.shell(t.with(string(text)), codeSpan, 0)
}

func recipes(t span, just bool) span {
	text := []byte(t.s)
	continued := false
	for start := 0; start < len(text); {
		end := len(text)
		if j := strings.IndexByte(t.s[start:], '\n'); j >= 0 {
			end = start + j
		}
		line := t.s[start:end]
		prefix := -1
		switch {
		case continued:
			prefix = 0
		case just && (strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t")):
			prefix = len(line) - len(strings.TrimLeft(line, " \t"))
		case !just && strings.HasPrefix(line, "\t"):
			prefix = 1
		}
		if prefix < 0 {
			for k := start; k < end; k++ {
				text[k] = ' '
			}
		} else if !continued {
			k := start + prefix
			for k < end && strings.IndexByte("@+-", text[k]) >= 0 {
				k++
			}
			for j := start; j < k; j++ {
				text[j] = ' '
			}
		}
		continued = prefix >= 0 && strings.HasSuffix(strings.TrimRight(line, " \t\r"), "\\")
		start = end + 1
	}
	return t.with(string(text))
}

var dockerInstruction = regexp.MustCompile(`(?i)^[ \t]*(RUN|CMD|ENTRYPOINT)[ \t]+`)

func (r *reader) dockerfile(t span) {
	s := t.s
	for start := 0; start < len(s); {
		end := start
		for {
			j := strings.IndexByte(s[end:], '\n')
			if j < 0 {
				end = len(s)
				break
			}
			if !strings.HasSuffix(strings.TrimRight(s[end:end+j], " \t\r"), "\\") {
				end += j
				break
			}
			end += j + 1
		}
		if m := dockerInstruction.FindStringIndex(s[start:end]); m != nil {
			k := start + m[1]
			for strings.HasPrefix(s[k:end], "--") {
				for k < end && !blank(s[k]) {
					k++
				}
				for k < end && blank(s[k]) {
					k++
				}
			}
			if strings.HasPrefix(s[k:end], "[") {
				r.tokens(lexJS(t.sub(k, end), true), false)
			} else {
				r.shell(t.sub(k, end), shellCommand, 0)
			}
		}
		start = end + 1
	}
}

var shebang = regexp.MustCompile(`^#![^\n]*?\b((?:ba|z|da|k|a)?sh|python[0-9.]*|node|bun|deno)\b`)

func readerKind(p, src string) string {
	base := path.Base(p)
	ext := strings.ToLower(path.Ext(base))
	switch ext {
	case ".md", ".mdx", ".markdown":
		return "md"
	case ".go":
		return "go"
	case ".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs":
		return "js"
	case ".py", ".pyi":
		return "py"
	case ".json", ".jsonc", ".jsonl", ".json5":
		return "json"
	case ".yaml", ".yml":
		return "yaml"
	case ".sh", ".bash", ".zsh", ".bats", ".ksh":
		return "sh"
	case ".mk":
		return "make"
	case ".just":
		return "just"
	case ".dockerfile":
		return "docker"
	}
	switch {
	case base == "Makefile" || base == "GNUmakefile" || base == "makefile":
		return "make"
	case base == "justfile" || base == "Justfile" || base == ".justfile":
		return "just"
	case base == "Dockerfile" || base == "Containerfile" || strings.HasPrefix(base, "Dockerfile."):
		return "docker"
	case ext == "" && strings.HasPrefix(src, "#!"):
		switch m := shebang.FindStringSubmatch(src); {
		case m == nil:
		case strings.HasPrefix(m[1], "python"):
			return "py"
		case strings.HasSuffix(m[1], "sh"):
			return "sh"
		default:
			return "js"
		}
	}
	return ""
}

func (r *reader) file(kind string, t span) {
	switch kind {
	case "md":
		r.markdown(t)
	case "go":
		r.tokens(lexGo(t), true)
	case "js":
		r.tokens(lexJS(t, false), true)
	case "json":
		r.tokens(lexJS(t, true), false)
	case "py":
		r.tokens(lexPython(t), true)
	case "yaml":
		r.yaml(t)
	case "sh":
		r.shell(t, shellCommand, 0)
	case "make":
		r.shell(recipes(t, false), shellCommand, 0)
	case "just":
		r.shell(recipes(t, true), shellCommand, 0)
	case "docker":
		r.dockerfile(t)
	}
}

func readCalls(p, src string) []envoyCall {
	r := &reader{}
	r.file(readerKind(p, src), plainSpan(src, 0))
	return r.result()
}
