package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/types/typeutil"
)

const reachStartsHow = "BuildKit's Dockerfile parser reads the release images and the YAML parser the release workflows' production jobs (the jobs that publish, and the jobs they need), the reusable workflows they call and the composite actions their steps use; mvdan.cc/sh parses each run step and each repository script a step runs (by a path, $GITHUB_WORKSPACE/<path>, $GITHUB_ACTION_PATH/<path>, or bash <path>), and each repository script such a script runs in turn, each shipped script that something running runs (its image's PATH, its ENTRYPOINT or CMD, a git hook path, a running script, or production Go code), each image ENTRYPOINT or CMD, and each shell script Go code hands to sh -c or bash -c, its text built from go/constant values, fmt.Sprintf formats, local string variables and the single return of the functions it calls (any other piece is a run-time value). Commands in command and process substitutions count. One row per program a command starts, after exec, command, the wrappers env, timeout, flock, nice, nohup, setsid, sudo and stdbuf, and shell functions (of the script, or of a repository file it sources) that run their arguments; a call of any other shell function, and a shell builtin, starts nothing. from: the command's line, with starter, the node that runs the file (thing:outside|github-actions for a release job, thing:outside|path-shim:<name> for a script found on PATH, thing:outside|git for a git hook, thing:outside|container-runtime for an image entry point, or the programs of the Go function that runs the script), or, for a script Go code builds, symbol: the function that hands it to the shell. to: the run function of the legion command or main package the words name, thing:outside|<program>, or open when the program word is a run-time value."

type reachShellStart struct {
	call     reachShellCall
	file     string
	line     int
	col      int
	expr     string
	starter  string
	symbol   string
	why      string
	image    string
	holes    map[string]string
	followed string
}

type reachStartEnd struct {
	end
	Starter string `json:"starter,omitempty"`
}

type reachStartRow struct {
	Kind string          `json:"kind"`
	Name string          `json:"name"`
	From []reachStartEnd `json:"from"`
	To   any             `json:"to"`
	Join join            `json:"join"`
	Via  []via           `json:"via"`
}

type reachThing struct {
	Thing string `json:"thing"`
}

type reachStarted struct {
	words   []string
	fixed   []bool
	raw     string
	open    bool
	through []string
	waits   bool
}

var reachShellBuiltins = map[string]bool{
	":": true, ".": true, "[": true, "alias": true, "bg": true, "bind": true, "break": true,
	"builtin": true, "caller": true, "cd": true, "command": true, "compgen": true, "complete": true,
	"continue": true, "declare": true, "dirs": true, "disown": true, "echo": true, "enable": true,
	"eval": true, "exec": true, "exit": true, "export": true, "false": true, "fc": true, "fg": true,
	"getopts": true, "hash": true, "help": true, "history": true, "jobs": true, "kill": true,
	"let": true, "local": true, "logout": true, "mapfile": true, "popd": true, "printf": true,
	"pushd": true, "pwd": true, "read": true, "readarray": true, "readonly": true, "return": true,
	"set": true, "shift": true, "shopt": true, "source": true, "suspend": true, "test": true,
	"times": true, "trap": true, "true": true, "type": true, "typeset": true, "ulimit": true,
	"umask": true, "unalias": true, "unset": true, "wait": true,
}

var reachWrappers = map[string]struct {
	withArg string
	before  int
}{
	"env": {"uC", 0}, "timeout": {"sk", 1}, "flock": {"wE", 1}, "nice": {"n", 0}, "nohup": {},
	"setsid": {}, "sudo": {"ugCDhpUrt", 0}, "stdbuf": {"ioe", 0},
}

func reachShellPrograms(call reachShellCall) []reachStarted {
	var out []reachStarted
	var through []string
	waits := !call.background
	i := call.program
	for i >= 0 && i < len(call.words) {
		word := call.words[i]
		if !call.fixed[i] || strings.Contains(word, "${LEGION_GO_") {
			switch call.raw[i] {
			case `"$@"`, "$@", `"$*"`, "$*":
				return out
			}
			return append(out, reachStarted{raw: call.raw[i], open: true, through: slices.Clone(through), waits: waits})
		}
		if word == "exec" || word == "command" {
			if word == "exec" {
				waits = false
			}
			for i++; i < len(call.words) && strings.HasPrefix(call.words[i], "-"); i++ {
				if call.words[i] == "-a" {
					i++
				}
			}
			continue
		}
		if reachShellBuiltins[word] {
			return out
		}
		out = append(out, reachStarted{words: call.words[i:], fixed: call.fixed[i:], raw: call.raw[i], through: slices.Clone(through), waits: waits})
		name := path.Base(word)
		rule, ok := reachWrappers[name]
		if !ok {
			return out
		}
		through = append(through, name)
		for i++; i < len(call.words); i++ {
			arg := call.words[i]
			if arg == "--" {
				i++
				break
			}
			if name == "env" && !strings.HasPrefix(arg, "-") && strings.Contains(arg, "=") {
				continue
			}
			if !strings.HasPrefix(arg, "-") || arg == "-" {
				break
			}
			if name == "env" && (arg == "-S" || strings.HasPrefix(arg, "--split-string")) {
				return out
			}
			if len(arg) == 2 && strings.ContainsRune(rule.withArg, rune(arg[1])) {
				i++
			}
		}
		i += rule.before
		if name == "flock" && i < len(call.words) && (call.words[i] == "-c" || call.words[i] == "--command") {
			return out
		}
	}
	return out
}

func reachShellRows(starts []reachShellStart, commands map[string]string, receive map[string]end, dests map[string]map[string]bool) []reachStartRow {
	var rows []reachStartRow
	for _, s := range starts {
		for _, started := range reachShellPrograms(s.call) {
			if s.followed != "" && started.raw == s.followed {
				continue
			}
			from := reachStartEnd{end: end{File: s.file, Line: s.line, Col: s.col, Symbol: s.symbol, Expr: s.expr}, Starter: s.starter}
			through := ""
			if len(started.through) > 0 {
				through = " through " + strings.Join(started.through, " and ")
			}
			add := func(name string, to any, detail string) {
				v := via{Medium: "process", Store: "child process", Name: name, Role: "start", Waits: started.waits, How: detail + "; " + s.why}
				if open, ok := to.(openEnd); ok {
					v.Open = open.Reason
				}
				rows = append(rows, reachStartRow{Kind: "process", Name: name, From: []reachStartEnd{from}, To: to, Join: join{By: "name", Detail: detail}, Via: []via{v}})
			}
			if started.open {
				what := "shell word " + started.raw
				if expr, ok := s.holes[strings.Trim(started.raw, `"{}$`)]; ok {
					what = "the Go value " + expr
				}
				add("", openEnd{Reason: "the program is a run-time value: " + what}, fmt.Sprintf("the shell runs a program it reads at run time%s", through))
				continue
			}
			words := started.words
			if n := slices.Index(started.fixed, false); n >= 0 {
				words = words[:n]
			}
			shown := strings.Join(words, " ")
			base := path.Base(words[0])
			if dests[s.image][words[0]] {
				continue
			}
			if target := reachStartTarget(commands, words); target != "" {
				if to, ok := receive[target]; ok {
					name := target
					if !strings.HasPrefix(target, "legion") {
						name = path.Base(target)
					}
					add(name, []end{to}, fmt.Sprintf("the shell runs `%s`%s; the words name %s", shown, through, name))
					continue
				}
			}
			if base == "legion" {
				add("", openEnd{Reason: fmt.Sprintf("the words `%s` name no legion command", shown)}, fmt.Sprintf("the shell runs `%s`%s", shown, through))
				continue
			}
			add(base, reachThing{Thing: "outside|" + base}, fmt.Sprintf("the shell runs `%s`%s, a program that no main package in the loaded Go modules builds", shown, through))
			if base == "go" {
				verb, dirs := reachGoCommand(reachShellCall{words: started.words, fixed: started.fixed, dir: s.call.dir, raw: make([]string, len(started.words))})
				for _, dir := range dirs {
					if to, ok := receive[dir]; ok && verb == "run" {
						add(path.Base(dir), []end{to}, fmt.Sprintf("the shell runs `%s`%s; go run builds and runs the main package %s", shown, through, dir))
					}
				}
			}
		}
	}
	text := func(row reachStartRow) string {
		b, _ := json.Marshal(row)
		return string(b)
	}
	slices.SortFunc(rows, func(a, b reachStartRow) int {
		return cmp.Or(cmp.Compare(a.From[0].File, b.From[0].File), cmp.Compare(a.From[0].Line, b.From[0].Line), cmp.Compare(a.Name, b.Name), cmp.Compare(a.From[0].Starter, b.From[0].Starter), cmp.Compare(text(a), text(b)))
	})
	return slices.CompactFunc(rows, func(a, b reachStartRow) bool { return text(a) == text(b) })
}

type reachPiece struct {
	text string
	file string
	line int
	col  int
	raw  bool
}

type reachTemplate struct {
	w      *world
	pieces []reachPiece
	holes  map[string]string
	parsed map[string]*ast.File
	frames []map[*types.Var]reachBound
}

type reachBound struct {
	info *types.Info
	body ast.Node
	expr ast.Expr
}

func (w *world) reachGoShells() []reachShellStart {
	var out []reachShellStart
	parsed := map[string]*ast.File{}
	var functions []*ssa.Function
	var collect func(fn *ssa.Function)
	collect = func(fn *ssa.Function) {
		functions = append(functions, fn)
		for _, anon := range fn.AnonFuncs {
			collect(anon)
		}
	}
	for _, fn := range w.functions {
		collect(fn)
	}
	slices.SortFunc(functions, func(a, b *ssa.Function) int { return cmp.Compare(a.Pos(), b.Pos()) })
	functions = slices.Compact(functions)
	for _, fn := range functions {
		root := fn.Syntax()
		if root == nil {
			continue
		}
		file, ok := w.files[w.fset.File(root.Pos())]
		if !ok {
			continue
		}
		ast.Inspect(root, func(n ast.Node) bool {
			if _, ok := n.(*ast.FuncLit); ok && n != root {
				return false
			}
			var list []ast.Expr
			switch n := n.(type) {
			case *ast.CompositeLit:
				list = n.Elts
			case *ast.CallExpr:
				list = n.Args
			default:
				return true
			}
			for i := range max(len(list)-2, 0) {
				shell, flag := reachConstString(file.info, list[i]), reachConstString(file.info, list[i+1])
				switch path.Base(shell) {
				case "sh", "bash", "dash", "ash":
				default:
					continue
				}
				if !strings.HasPrefix(flag, "-") || !strings.Contains(flag, "c") || strings.Trim(flag[1:], "abcefhklmnptuvxCEHPT") != "" {
					continue
				}
				t := &reachTemplate{w: w, holes: map[string]string{}, parsed: parsed}
				t.eval(file.info, root, list[i+2], 0)
				var text strings.Builder
				for _, p := range t.pieces {
					text.WriteString(p.text)
				}
				calls, err := reachShellCalls(text.String(), "")
				if err != nil {
					at := w.fset.PositionFor(list[i].Pos(), false)
					fmt.Fprintf(os.Stderr, "process starts: the script %s hands to %s %s at %s:%d does not parse: %v\n", reachShortSymbol(fn), shell, flag, file.name, at.Line, err)
					continue
				}
				at := w.fset.PositionFor(list[i].Pos(), false)
				show := make([]string, 0, 2*len(t.holes))
				for name, expr := range t.holes {
					show = append(show, "${"+name+"}", "<"+strings.SplitN(expr, " (", 2)[0]+">")
				}
				replacer := strings.NewReplacer(show...)
				for _, call := range calls {
					p, line, col := t.place(call.offset)
					out = append(out, reachShellStart{call: call, file: p.file, line: line, col: col,
						expr:   replacer.Replace(text.String()[call.offset:call.end]),
						symbol: fn.String(), holes: t.holes,
						why: fmt.Sprintf("%s hands the script to %s %s at %s:%d", reachShortSymbol(fn), shell, flag, file.name, at.Line)})
				}
			}
			return true
		})
	}
	return out
}

func reachConstString(info *types.Info, expr ast.Expr) string {
	if tv, ok := info.Types[expr]; ok && tv.Value != nil && tv.Value.Kind() == constant.String {
		return constant.StringVal(tv.Value)
	}
	return ""
}

func (t *reachTemplate) place(offset int) (reachPiece, int, int) {
	at := 0
	for _, p := range t.pieces {
		if offset < at+len(p.text) {
			k := offset - at
			if !p.raw {
				return p, p.line, p.col
			}
			before := p.text[:k]
			if nl := strings.LastIndexByte(before, '\n'); nl >= 0 {
				return p, p.line + strings.Count(before, "\n"), k - nl
			}
			return p, p.line, p.col + k
		}
		at += len(p.text)
	}
	if len(t.pieces) == 0 {
		return reachPiece{}, 0, 0
	}
	last := t.pieces[len(t.pieces)-1]
	return last, last.line, last.col
}

func (t *reachTemplate) at(pos token.Pos) (string, int, int) {
	p := t.w.fset.PositionFor(pos, false)
	return t.w.files[t.w.fset.File(pos)].name, p.Line, p.Column
}

func (t *reachTemplate) eval(info *types.Info, body ast.Node, expr ast.Expr, depth int) {
	expr = ast.Unparen(expr)
	if text := reachConstString(info, expr); text != "" || info.Types[expr].Value != nil {
		t.constant(info, expr, text)
		return
	}
	if depth < 8 {
		switch e := expr.(type) {
		case *ast.BinaryExpr:
			if e.Op == token.ADD {
				t.eval(info, body, e.X, depth)
				t.eval(info, body, e.Y, depth)
				return
			}
		case *ast.Ident:
			if t.variable(info, body, e, depth) {
				return
			}
		case *ast.CallExpr:
			if t.call(info, body, e, depth) {
				return
			}
		}
	}
	t.hole(expr)
}

func (t *reachTemplate) hole(expr ast.Expr) {
	name := fmt.Sprintf("LEGION_GO_%d", len(t.holes))
	file, line, col := t.at(expr.Pos())
	t.holes[name] = fmt.Sprintf("%s (%s:%d)", types.ExprString(expr), file, line)
	t.pieces = append(t.pieces, reachPiece{text: "${" + name + "}", file: file, line: line, col: col})
}

func (t *reachTemplate) constant(info *types.Info, expr ast.Expr, text string) {
	switch e := expr.(type) {
	case *ast.BasicLit:
		file, line, col := t.at(e.Pos())
		t.pieces = append(t.pieces, reachPiece{text: text, file: file, line: line, col: col + 1, raw: strings.HasPrefix(e.Value, "`")})
		return
	case *ast.BinaryExpr:
		if e.Op == token.ADD {
			t.constant(info, ast.Unparen(e.X), reachConstString(info, e.X))
			t.constant(info, ast.Unparen(e.Y), reachConstString(info, e.Y))
			return
		}
	case *ast.Ident, *ast.SelectorExpr:
		id, _ := e.(*ast.Ident)
		if sel, ok := e.(*ast.SelectorExpr); ok {
			id = sel.Sel
		}
		if obj := info.Uses[id]; obj != nil {
			if pieces := t.declared(obj, 0); pieces != nil && reachJoined(pieces) == text {
				t.pieces = append(t.pieces, pieces...)
				return
			}
		}
	}
	file, line, col := t.at(expr.Pos())
	t.pieces = append(t.pieces, reachPiece{text: text, file: file, line: line, col: col})
}

func (t *reachTemplate) declared(obj types.Object, depth int) []reachPiece {
	if obj == nil || obj.Pkg() == nil || depth > 8 {
		return nil
	}
	src, ok := t.w.files[t.w.fset.File(obj.Pos())]
	if !ok {
		return nil
	}
	f := t.parsed[src.name]
	if f == nil {
		var err error
		if f, err = parser.ParseFile(token.NewFileSet(), src.name, src.text, 0); err != nil {
			return nil
		}
		t.parsed[src.name] = f
	}
	want := t.w.fset.PositionFor(obj.Pos(), false)
	var value ast.Expr
	ast.Inspect(f, func(n ast.Node) bool {
		if spec, ok := n.(*ast.ValueSpec); ok && value == nil {
			for i, name := range spec.Names {
				if name.Name == obj.Name() && i < len(spec.Values) && reachPositionIn(src.text, int(name.Pos())-1).Line == want.Line {
					value = spec.Values[i]
				}
			}
		}
		return value == nil
	})
	pieces := []reachPiece{}
	var walk func(ast.Expr) bool
	walk = func(e ast.Expr) bool {
		switch e := ast.Unparen(e).(type) {
		case *ast.BasicLit:
			text, err := strconv.Unquote(e.Value)
			if e.Kind != token.STRING || err != nil {
				return false
			}
			p := reachPositionIn(src.text, int(e.Pos())-1)
			pieces = append(pieces, reachPiece{text: text, file: src.name, line: p.Line, col: p.Column + 1, raw: strings.HasPrefix(e.Value, "`")})
			return true
		case *ast.BinaryExpr:
			return e.Op == token.ADD && walk(e.X) && walk(e.Y)
		case *ast.Ident:
			more := t.declared(obj.Pkg().Scope().Lookup(e.Name), depth+1)
			pieces = append(pieces, more...)
			return more != nil
		case *ast.SelectorExpr:
			x, ok := e.X.(*ast.Ident)
			if !ok {
				return false
			}
			for _, imp := range f.Imports {
				path, err := strconv.Unquote(imp.Path.Value)
				if err != nil {
					continue
				}
				for _, pkg := range obj.Pkg().Imports() {
					name := pkg.Name()
					if imp.Name != nil {
						name = imp.Name.Name
					}
					if pkg.Path() == path && name == x.Name {
						more := t.declared(pkg.Scope().Lookup(e.Sel.Name), depth+1)
						pieces = append(pieces, more...)
						return more != nil
					}
				}
			}
		}
		return false
	}
	if value == nil || !walk(value) {
		return nil
	}
	return pieces
}

func reachJoined(pieces []reachPiece) string {
	var text strings.Builder
	for _, p := range pieces {
		text.WriteString(p.text)
	}
	return text.String()
}

func reachPositionIn(text []byte, offset int) token.Position {
	if offset < 0 || offset > len(text) {
		return token.Position{}
	}
	before := text[:offset]
	line := 1 + strings.Count(string(before), "\n")
	col := offset + 1
	if nl := strings.LastIndexByte(string(before), '\n'); nl >= 0 {
		col = offset - nl
	}
	return token.Position{Line: line, Column: col}
}

func (t *reachTemplate) variable(info *types.Info, body ast.Node, id *ast.Ident, depth int) bool {
	obj, ok := info.Uses[id].(*types.Var)
	if !ok {
		return false
	}
	if n := len(t.frames); n > 0 {
		if bound, ok := t.frames[n-1][obj]; ok {
			frames := t.frames
			t.frames = t.frames[:n-1]
			t.eval(bound.info, bound.body, bound.expr, depth+1)
			t.frames = frames
			return true
		}
	}
	if obj.Pkg() != nil && obj.Parent() == obj.Pkg().Scope() {
		pieces := t.declared(obj, 0)
		if pieces == nil {
			return false
		}
		t.pieces = append(t.pieces, pieces...)
		return true
	}
	type assignment struct {
		pos    token.Pos
		value  ast.Expr
		append bool
	}
	var list []assignment
	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			if len(n.Lhs) != len(n.Rhs) || n.Pos() >= id.Pos() {
				return true
			}
			for i, lhs := range n.Lhs {
				if l, ok := lhs.(*ast.Ident); ok && (info.Defs[l] == obj || info.Uses[l] == obj) {
					switch n.Tok {
					case token.ASSIGN, token.DEFINE:
						list = append(list, assignment{n.Pos(), n.Rhs[i], false})
					case token.ADD_ASSIGN:
						list = append(list, assignment{n.Pos(), n.Rhs[i], true})
					}
				}
			}
		case *ast.ValueSpec:
			for i, name := range n.Names {
				if info.Defs[name] == obj && i < len(n.Values) && n.Pos() < id.Pos() {
					list = append(list, assignment{n.Pos(), n.Values[i], false})
				}
			}
		}
		return true
	})
	start := -1
	for i, a := range list {
		if !a.append {
			start = i
		}
	}
	if start < 0 {
		return false
	}
	for _, a := range list[start:] {
		t.eval(info, body, a.value, depth+1)
	}
	return true
}

func reachScriptStarters(scripts []reachScript, k int, in map[string]map[string]bool, seen map[int]bool) []string {
	s := scripts[k]
	switch {
	case s.starter != "":
		return []string{s.starter}
	case s.holder != nil:
		return slices.Sorted(maps.Keys(in[functionKey(s.holder)]))
	case s.from > 0 && !seen[k]:
		seen[k] = true
		return reachScriptStarters(scripts, s.from-1, in, seen)
	}
	return nil
}

func reachIndent(lines []string, n int) int {
	if n < 1 || n > len(lines) {
		return 0
	}
	return len(lines[n-1]) - len(strings.TrimLeft(lines[n-1], " "))
}

func (t *reachTemplate) call(info *types.Info, body ast.Node, call *ast.CallExpr, depth int) bool {
	callee := typeutil.StaticCallee(info, call)
	if callee == nil {
		return false
	}
	if callee.FullName() == "fmt.Sprintf" && len(call.Args) > 0 {
		format := &reachTemplate{w: t.w, holes: map[string]string{}, parsed: t.parsed}
		format.eval(info, body, call.Args[0], depth)
		if len(format.holes) > 0 {
			return false
		}
		args := call.Args[1:]
		next := 0
		for _, p := range format.pieces {
			last := 0
			for k := 0; k < len(p.text); k++ {
				if p.text[k] != '%' {
					continue
				}
				t.pieces = append(t.pieces, reachSlice(p, last, k))
				j := k + 1
				for j < len(p.text) && strings.IndexByte("+-# 0123456789.", p.text[j]) >= 0 {
					j++
				}
				if j >= len(p.text) {
					return false
				}
				switch verb := p.text[j]; {
				case verb == '%':
					t.pieces = append(t.pieces, reachSlice(p, j, j+1))
				case verb == '[' || verb == '*' || next >= len(args):
					return false
				case verb == 's' || verb == 'v':
					t.eval(info, body, args[next], depth)
					next++
				case verb == 'd' && info.Types[args[next]].Value != nil:
					file, line, col := t.at(args[next].Pos())
					t.pieces = append(t.pieces, reachPiece{text: info.Types[args[next]].Value.ExactString(), file: file, line: line, col: col})
					next++
				default:
					t.hole(args[next])
					next++
				}
				k, last = j, j+1
			}
			t.pieces = append(t.pieces, reachSlice(p, last, len(p.text)))
		}
		return true
	}
	fn := t.w.functions[callee]
	if fn == nil {
		return false
	}
	decl, ok := fn.Syntax().(*ast.FuncDecl)
	if !ok || decl.Body == nil {
		return false
	}
	src, ok := t.w.files[t.w.fset.File(decl.Pos())]
	if !ok {
		return false
	}
	var returns []*ast.ReturnStmt
	ast.Inspect(decl.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			returns = append(returns, n)
		}
		return true
	})
	if len(returns) != 1 || len(returns[0].Results) != 1 {
		return false
	}
	frame := map[*types.Var]reachBound{}
	if sig, ok := callee.Type().(*types.Signature); ok && !sig.Variadic() && sig.Params().Len() == len(call.Args) {
		for i := range sig.Params().Len() {
			frame[sig.Params().At(i)] = reachBound{info, body, call.Args[i]}
		}
	}
	t.frames = append(t.frames, frame)
	t.eval(src.info, decl, returns[0].Results[0], depth+1)
	t.frames = t.frames[:len(t.frames)-1]
	return true
}

func reachSlice(p reachPiece, from, to int) reachPiece {
	q := p
	q.text = p.text[from:to]
	if !p.raw || from == 0 {
		return q
	}
	before := p.text[:from]
	if nl := strings.LastIndexByte(before, '\n'); nl >= 0 {
		q.line = p.line + strings.Count(before, "\n")
		q.col = from - nl
	} else {
		q.col = p.col + from
	}
	return q
}
