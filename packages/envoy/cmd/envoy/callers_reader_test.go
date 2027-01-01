package main

import (
	"errors"
	"io"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	gmtext "github.com/yuin/goldmark/text"
	"gopkg.in/yaml.v3"
	"mvdan.cc/sh/v3/syntax"
)

type place int

const (
	codeSpan place = iota + 1
	shellCommand
	literalString
	argumentList
	commandObject
)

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
	"xargs":   {"-a", "-d", "-E", "-I", "-L", "-n", "-P", "-s", "--arg-file", "--delimiter", "--max-args", "--max-procs", "--max-chars", "--process-slot-var"},
	"setsid":  nil,
	"nice":    {"-n", "--adjustment"},
	"stdbuf":  {"-i", "-o", "-e", "--input", "--output", "--error"},
}

var goRunValues = []string{"-C", "-asmflags", "-buildmode", "-compiler", "-coverpkg", "-covermode", "-exec", "-gccgoflags", "-gcflags", "-installsuffix", "-ldflags", "-mod", "-modfile", "-o", "-overlay", "-p", "-pgo", "-pkgdir", "-tags", "-toolexec"}

var shells = map[string]bool{"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true, "ash": true}

var assignment = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*\+?=`)

func takesNext(t string, values []string, clusters bool) bool {
	if strings.Contains(t, "=") || slices.Contains(values, t) {
		return !strings.Contains(t, "=")
	}
	if !clusters || strings.HasPrefix(t, "--") {
		return false
	}
	for k := 1; k < len(t); k++ {
		if slices.Contains(values, "-"+t[k:k+1]) {
			return k == len(t)-1
		}
	}
	return false
}

func skipOptions(ws []word, i int, values []string, clusters bool) int {
	for i < len(ws) {
		t := ws[i].text
		if t == "--" && !ws[i].quoted {
			return i + 1
		}
		if len(t) < 2 || t[0] != '-' {
			return i
		}
		i++
		if takesNext(t, values, clusters) {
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
			i = skipOptions(ws, i+1, values, true)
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
			j := skipOptions(ws, i+2, goRunValues, false)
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

var placeholder = regexp.MustCompile(`<[A-Za-z][\w .-]{0,60}>`)

var actionsExpression = regexp.MustCompile(`\$\{\{[^\n]*?\}\}`)

var printfVerb = regexp.MustCompile(`%(?:\[\d+\])?[-+# 0]*(?:\d+|\*)?(?:\.(?:\d+|\*))?[a-zA-Z]`)

func opaqueText(text string) bool {
	return (strings.ContainsAny(text, "${}(") && !strings.HasPrefix(text, "-")) || printfVerb.MatchString(text)
}

func blank(c byte) bool { return c == ' ' || c == '\t' || c == '\r' }

func shellText(t span, p place) span {
	text := []byte(t.s)
	if p != shellCommand {
		for _, m := range placeholder.FindAllIndex(text, -1) {
			text[m[0]], text[m[1]-1] = '{', '}'
			for k := m[0] + 1; k < m[1]-1; k++ {
				if text[k] == ' ' {
					text[k] = '_'
				}
			}
		}
	}
	for _, m := range actionsExpression.FindAllIndex(text, -1) {
		for k := m[0] + 2; k < m[1]-1; k++ {
			text[k] = '_'
		}
	}
	return t.with(string(text))
}

func parseShell(s string) (*syntax.File, error) {
	return syntax.NewParser(syntax.RecoverErrors(16)).Parse(strings.NewReader(s), "")
}

func refusedAt(err error) (int, bool) {
	var parse syntax.ParseError
	var lang syntax.LangError
	switch {
	case errors.As(err, &parse):
		return int(parse.Pos.Offset()), !parse.Pos.IsRecovered()
	case errors.As(err, &lang):
		return int(lang.Pos.Offset()), !lang.Pos.IsRecovered()
	}
	return 0, false
}

type shellWalk struct {
	r          *reader
	t          span
	p          place
	depth, end int
}

func (r *reader) shell(t span, p place, depth int) {
	if depth > 8 || !strings.Contains(t.s, "envoy") {
		return
	}
	sw := &shellWalk{r: r, t: shellText(t, p), p: p, depth: depth}
	sw.read(0, len(sw.t.s))
}

func (sw *shellWalk) read(from, to int) {
	for from < to {
		f, err := parseShell(sw.t.s[from:to])
		if err == nil {
			sw.end = to
			sw.file(f, from)
			return
		}
		at, ok := refusedAt(err)
		if !ok {
			return
		}
		cut := from + at
		if cut >= to {
			nl := strings.LastIndexByte(sw.t.s[from:to-1], '\n')
			if nl < 0 {
				return
			}
			cut = from + nl
		}
		if cut > from {
			sw.read(from, cut)
		}
		from = cut + 1
	}
}

func (sw *shellWalk) file(f *syntax.File, base int) {
	syntax.Walk(f, func(n syntax.Node) bool {
		switch n := n.(type) {
		case *syntax.CallExpr:
			sw.call(n, base)
		case *syntax.Assign:
			if n.Array != nil && !n.Append {
				var ws []word
				for _, e := range n.Array.Elems {
					if e.Value != nil {
						w := sw.word(e.Value, base)
						w.assign = false
						ws = append(ws, w)
					}
				}
				sw.r.argv(ws, argumentList, nil)
			}
		}
		return true
	})
}

func (sw *shellWalk) call(c *syntax.CallExpr, base int) {
	if len(c.Args) == 0 {
		return
	}
	ws := make([]word, len(c.Args))
	for k, a := range c.Args {
		ws[k] = sw.word(a, base)
	}
	head, rest, script := commandStart(ws)
	switch {
	case head >= 0:
		sw.r.add(ws[head], ws[rest:], sw.p)
	case script >= 0 && ws[script].source.s != "":
		sw.r.shell(ws[script].source, shellCommand, sw.depth+1)
	}
}

func (sw *shellWalk) offset(base int, p syntax.Pos) int {
	if p.IsRecovered() {
		return len(sw.t.s)
	}
	return min(len(sw.t.s), base+int(p.Offset()))
}

func align(src, value string, from int) []int {
	pos := make([]int, len(value))
	j := from
	for i := range len(value) {
		for j < len(src) && src[j] != value[i] {
			j++
		}
		pos[i] = min(j, len(src))
		j++
	}
	return pos
}

func (sw *shellWalk) lit(sb *spanBuilder, l *syntax.Lit, base int, escapable string) bool {
	v := l.Value
	pos := align(sw.t.s, v, sw.offset(base, l.ValuePos))
	quoted := false
	for k := 0; k < len(v); k++ {
		if v[k] == '\\' && k+1 < len(v) && (escapable == "" || strings.IndexByte(escapable, v[k+1]) >= 0) {
			quoted = true
			k++
		}
		sb.add(v[k:k+1], sw.t.at(pos[k]))
	}
	return quoted
}

func (sw *shellWalk) quoted(sb *spanBuilder, q *syntax.SglQuoted, base int) {
	from := sw.offset(base, q.Left) + 1
	if q.Dollar {
		from++
	}
	v := q.Value
	if q.Right.IsRecovered() && from < sw.end {
		v = sw.t.s[from:sw.end]
	}
	pos := align(sw.t.s, v, from)
	for k := 0; k < len(v); {
		if q.Dollar && v[k] == '\\' && k+1 < len(v) {
			n, text := escape(v, k+1, len(v))
			sb.add(text, sw.t.at(pos[k]))
			k = n
			continue
		}
		sb.add(v[k:k+1], sw.t.at(pos[k]))
		k++
	}
}

func (sw *shellWalk) raw(sb *spanBuilder, n syntax.Node, base int) {
	from, to := sw.offset(base, n.Pos()), sw.offset(base, n.End())
	if _, ok := n.(*syntax.CmdSubst); ok {
		sb.add("$(…)", sw.t.at(from))
		return
	}
	if to <= from {
		to = len(sw.t.s)
	}
	for k := from; k < to; k++ {
		sb.add(sw.t.s[k:k+1], sw.t.at(k))
	}
}

func (sw *shellWalk) word(w *syntax.Word, base int) word {
	var sb spanBuilder
	out := word{at: sw.t.at(sw.offset(base, w.Pos()))}
	for _, part := range w.Parts {
		switch x := part.(type) {
		case *syntax.Lit:
			out.quoted = sw.lit(&sb, x, base, "") || out.quoted
		case *syntax.SglQuoted:
			out.quoted = true
			sw.quoted(&sb, x, base)
		case *syntax.DblQuoted:
			out.quoted = true
			for _, inner := range x.Parts {
				if l, ok := inner.(*syntax.Lit); ok {
					sw.lit(&sb, l, base, "$`\"\\")
					continue
				}
				sw.raw(&sb, inner, base)
				out.opaque = true
			}
		default:
			sw.raw(&sb, part, base)
			out.opaque = true
		}
	}
	text := sb.span()
	out.text = text.s
	out.end = sw.t.at(sw.offset(base, w.End()))
	if len(text.pos) > 0 {
		out.end = text.pos[len(text.pos)-1] + 1
	}
	if l, ok := w.Parts[0].(*syntax.Lit); ok && assignment.MatchString(l.Value) {
		out.assign = true
	}
	if printfVerb.MatchString(out.text) || (strings.ContainsAny(out.text, "{}") && out.text != "{" && out.text != "}") {
		out.opaque = true
	}
	if strings.Contains(out.text, "envoy") {
		out.source = text
	}
	return out
}

func (r *reader) argv(ws []word, p place, scripts func(int) bool) {
	if len(ws) == 0 {
		return
	}
	head, rest, script := commandStart(ws)
	switch {
	case head >= 0:
		r.add(ws[head], ws[rest:], p)
	case script >= 0 && scripts != nil && scripts(script):
	case script >= 0 && ws[script].source.s != "":
		r.shell(ws[script].source, shellCommand, 1)
	}
}

// commandFields holds the fields of one object that can name its command: command, args and
// entrypoint, each under the key that its reader gives it. A later field replaces an earlier one
// with the same key.
type commandFields[V any] map[string]V

// keep holds value when key names a command field.
func (f commandFields[V]) keep(key string, value V) {
	switch key {
	case "command", "args", "entrypoint":
		f[key] = value
	}
}

// readCommand reads the command that an object's fields name, for the YAML and literal readers
// alike: command with args, then entrypoint with command, each pair joined into one command object
// where both values decode and the first has words, and a lone command field as an argument list.
// value decodes a field's value into its words and the function that reads a shell script among
// them (nil: argv reads it), or gives false for a value that is not a string or a list of strings.
// lone gives the text of a lone command field that is a string holding envoy, or false.
func (f commandFields[V]) readCommand(r *reader, value func(V) ([]word, func(int) bool, bool), lone func(V) (span, bool)) {
	pair := func(a, b string) {
		first, ok := f[a]
		second, ok2 := f[b]
		if !ok || !ok2 {
			return
		}
		ws, scripts, ok := value(first)
		rest, restScripts, ok2 := value(second)
		if ok && ok2 && len(ws) > 0 {
			r.argv(append(ws, rest...), commandObject, joinScripts(scripts, len(ws), restScripts))
		}
	}
	pair("command", "args")
	pair("entrypoint", "command")
	if c, ok := f["command"]; ok && len(f) == 1 {
		if t, ok := lone(c); ok {
			r.argv(splitWords(t), argumentList, nil)
		}
	}
}

// joinScripts reads a script among the words of two values joined, the first value's n words
// first, with the function of the value that holds it (nil: argv reads it).
func joinScripts(first func(int) bool, n int, second func(int) bool) func(int) bool {
	if first == nil && second == nil {
		return nil
	}
	return func(script int) bool {
		if script < n {
			return first != nil && first(script)
		}
		return second != nil && second(script-n)
	}
}

func splitWords(t span) []word {
	sw := &shellWalk{r: &reader{}, t: shellText(t, argumentList), p: argumentList}
	var ws []word
	for w, err := range syntax.NewParser().WordsSeq(strings.NewReader(sw.t.s)) {
		if err != nil {
			break
		}
		ws = append(ws, sw.word(w, 0))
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

func (r *reader) yaml(t span) error {
	lines := lineStarts(t.s)
	dec := yaml.NewDecoder(strings.NewReader(t.s))
	for {
		var doc yaml.Node
		if err := dec.Decode(&doc); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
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
			r.argv(ws, argumentList, func(script int) bool {
				r.shell(yamlSpan(t, lines, nodes[script]), shellCommand, 1)
				return true
			})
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
	fields := commandFields[*yaml.Node]{}
	for k := 0; k+1 < len(content); k += 2 {
		fields.keep(content[k].Value, content[k+1])
	}
	value := func(n *yaml.Node) ([]word, func(int) bool, bool) {
		switch n.Kind {
		case yaml.ScalarNode:
			return splitWords(yamlSpan(t, lines, n)), nil, true
		case yaml.SequenceNode:
			var ws []word
			for _, c := range n.Content {
				if c.Kind != yaml.ScalarNode {
					return nil, nil, false
				}
				ws = append(ws, yamlWord(t, lines, c))
			}
			return ws, nil, true
		}
		return nil, nil, false
	}
	lone := func(c *yaml.Node) (span, bool) {
		if c.Kind != yaml.ScalarNode || !strings.Contains(c.Value, "envoy") {
			return span{}, false
		}
		return yamlSpan(t, lines, c), true
	}
	fields.readCommand(r, value, lone)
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
	doc := goldmark.New(goldmark.WithExtensions(extension.Table)).Parser().Parse(gmtext.NewReader(src))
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
			r.shell(unprompt(sb.span()), codeSpan, 0)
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

func unprompt(t span) span {
	text := []byte(t.s)
	for _, m := range prompt.FindAllIndex(text, -1) {
		text[m[1]-2] = ' '
	}
	return t.with(string(text))
}

func (r *reader) fence(lang string, t span) {
	if !strings.Contains(t.s, "envoy") {
		return
	}
	if kind := fenceReaders[strings.Trim(lang, "{}.")]; kind != "" {
		r.file(kind, t)
		return
	}
	r.shell(unprompt(t), codeSpan, 0)
}

var makeRule = regexp.MustCompile(`^[^\s#=:][^#=:;]*::?[^=;]*;`)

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
		case !just:
			if m := makeRule.FindStringIndex(line); m != nil {
				prefix = m[1]
			}
		}
		if prefix < 0 {
			for k := start; k < end; k++ {
				text[k] = ' '
			}
		} else if !continued {
			k := start + prefix
			for k < end && (blank(text[k]) || strings.IndexByte("@+-", text[k]) >= 0) {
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

func closeMake(s string, open int) int {
	closer := byte(')')
	if s[open] == '{' {
		closer = '}'
	}
	depth := 0
	for k := open; k < len(s); k++ {
		switch s[k] {
		case s[open]:
			depth++
		case closer:
			depth--
			if depth == 0 {
				return k + 1
			}
		case '\n':
			if s[k-1] != '\\' {
				return -1
			}
		}
	}
	return -1
}

func makeVars(t span) span {
	var sb spanBuilder
	s := t.s
	for k := 0; k < len(s); {
		if s[k] != '$' || k+1 >= len(s) {
			sb.add(s[k:k+1], t.at(k))
			k++
			continue
		}
		switch c := s[k+1]; {
		case c == '$':
			sb.add("$", t.at(k))
			k += 2
		case c == '(' || c == '{':
			if end := closeMake(s, k+1); end > 0 {
				sb.add("${_}", t.at(k))
				k = end
				continue
			}
			sb.add("$", t.at(k))
			k++
		case c == '\n' || blank(c):
			sb.add("$", t.at(k))
			k++
		default:
			sb.add("${_}", t.at(k))
			k += 2
		}
	}
	return sb.span()
}

func (r *reader) makefile(t span) {
	s := t.s
	for k := 0; ; {
		j := strings.Index(s[k:], "$(shell")
		if j < 0 {
			break
		}
		open := k + j + 1
		k = open
		end := closeMake(s, open)
		line := s[strings.LastIndexByte(s[:open], '\n')+1 : open]
		if end < 0 || open+6 >= end || !blank(s[open+6]) || strings.HasPrefix(strings.TrimLeft(line, " \t"), "#") {
			continue
		}
		r.shell(makeVars(t.sub(open+6, end-1)), shellCommand, 0)
	}
	r.shell(makeVars(recipes(t, false)), shellCommand, 0)
}

var dockerInstruction = regexp.MustCompile(`(?i)^\s*(ONBUILD\s+)?(HEALTHCHECK(?:\s+--\S+)*\s+)?(RUN|CMD|ENTRYPOINT)\s+`)

var dockerFrom = regexp.MustCompile(`(?i)^[ \t]*FROM[ \t]`)

var dockerHeredoc = regexp.MustCompile(`^<<(-?)(["']?)([A-Za-z_][A-Za-z0-9_]*)(["']?)`)

func execForm(t span) ([]word, bool) {
	toks := lexJS(t, true)
	if len(toks) < 2 || toks[0].kind != '[' || toks[len(toks)-1].kind != ']' {
		return nil, false
	}
	var ws []word
	for k := 1; k < len(toks)-1; k++ {
		switch toks[k].kind {
		case 's':
			ws = append(ws, literalWord(&toks[k]))
		case ',':
		default:
			return nil, false
		}
	}
	return ws, true
}

func (r *reader) dockerfile(t span) {
	s := t.s
	var entrypoint, cmd []word
	stage := func() {
		if len(entrypoint) > 0 && len(cmd) > 0 {
			r.argv(append(slices.Clone(entrypoint), cmd...), commandObject, nil)
		}
		entrypoint, cmd = nil, nil
	}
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
		next := end + 1
		flat := []byte(s[start:end])
		for k := range flat {
			if flat[k] == '\\' && k+1 < len(flat) && (flat[k+1] == '\n' || flat[k+1] == '\r') {
				flat[k] = ' '
			}
			if flat[k] == '\n' || flat[k] == '\r' {
				flat[k] = ' '
			}
		}
		if dockerFrom.Match(flat) {
			stage()
		}
		if m := dockerInstruction.FindSubmatchIndex(flat); m != nil {
			k := m[1]
			for strings.HasPrefix(string(flat[k:]), "--") {
				for k < len(flat) && !blank(flat[k]) && flat[k] != '\n' {
					k++
				}
				for k < len(flat) && (blank(flat[k]) || flat[k] == '\n') {
					k++
				}
			}
			text := t.sub(start+k, end)
			own := m[2] < 0 && m[4] < 0
			instruction := strings.ToUpper(string(flat[m[6]:m[7]]))
			switch h := dockerHeredoc.FindStringSubmatch(text.s); {
			case h != nil && instruction == "RUN":
				after := strings.Fields(text.s[len(h[0]):])
				script := len(after) == 0 || shells[path.Base(after[0])]
				if !script {
					r.shell(text, shellCommand, 0)
				}
				body := min(next, len(s))
				for next < len(s) {
					lineEnd := strings.IndexByte(s[next:], '\n')
					if lineEnd < 0 {
						lineEnd = len(s) - next
					}
					line := strings.TrimRight(s[next:next+lineEnd], "\r")
					if h[1] == "-" {
						line = strings.TrimLeft(line, "\t")
					}
					if line == h[3] {
						break
					}
					next += lineEnd + 1
				}
				if script && body < next {
					r.shell(t.sub(body, min(next, len(s))), shellCommand, 0)
				}
				if j := strings.IndexByte(s[min(next, len(s)):], '\n'); j >= 0 {
					next += j + 1
				} else {
					next = len(s)
				}
			case strings.HasPrefix(text.s, "["):
				r.tokens(lexJS(text, true), false)
				if ws, ok := execForm(text); ok && own && instruction == "ENTRYPOINT" {
					entrypoint = ws
				} else if ok && own && instruction == "CMD" {
					cmd = ws
				}
			default:
				r.shell(text, shellCommand, 0)
			}
		}
		start = next
	}
	stage()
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
		_ = r.yaml(t)
	case "sh":
		r.shell(t, shellCommand, 0)
	case "make":
		r.makefile(t)
	case "just":
		r.shell(recipes(t, true), shellCommand, 0)
	case "docker":
		r.dockerfile(t)
	}
}

func readCalls(p, src string) ([]envoyCall, bool) {
	r := &reader{}
	if kind := readerKind(p, src); kind != "yaml" {
		r.file(kind, plainSpan(src, 0))
	} else if err := r.yaml(plainSpan(src, 0)); err != nil {
		return r.result(), false
	}
	return r.result(), true
}
