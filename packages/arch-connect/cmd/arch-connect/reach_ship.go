package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/moby/buildkit/frontend/dockerfile/parser"
	"golang.org/x/tools/go/ssa"
	"gopkg.in/yaml.v3"
	"mvdan.cc/sh/v3/syntax"
)

type reachSite struct {
	File string `json:"file"`
	Line int    `json:"line"`
	Why  string `json:"why,omitempty"`
}

type reachShipped struct {
	dir  string
	how  string
	site reachSite
	by   reachSite
}

type reachScript struct {
	file    string
	dest    string
	image   string
	by      reachSite
	runs    *reachSite
	starter string
	text    string
	holder  *ssa.Function
	from    int
}

var reachGitHooks = map[string]bool{
	"applypatch-msg": true, "pre-applypatch": true, "post-applypatch": true, "pre-commit": true,
	"pre-merge-commit": true, "prepare-commit-msg": true, "commit-msg": true, "post-commit": true,
	"pre-rebase": true, "post-checkout": true, "post-merge": true, "pre-push": true,
	"pre-receive": true, "update": true, "proc-receive": true, "post-receive": true,
	"post-update": true, "reference-transaction": true, "push-to-checkout": true,
	"pre-auto-gc": true, "post-rewrite": true, "sendemail-validate": true,
	"fsmonitor-watchman": true, "post-index-change": true,
}

func reachExcluded(file string) bool {
	parts := strings.Split(file, "/")
	for _, part := range parts[:len(parts)-1] {
		switch part {
		case "testdata", "loadtest", "load-test", "load_test":
			return true
		}
	}
	return strings.Contains(parts[len(parts)-1], "_test.")
}

func reachHookSetting(call reachShellCall, oneShot bool) (string, bool) {
	for i, w := range call.words {
		if !call.fixed[i] {
			continue
		}
		dir := ""
		if key, value, ok := strings.Cut(w, "="); ok && oneShot && strings.EqualFold(key, "core.hooksPath") {
			dir = value
		} else if strings.EqualFold(w, "core.hooksPath") && i+1 < len(call.words) && call.fixed[i+1] {
			dir = call.words[i+1]
		}
		if path.IsAbs(dir) && dir != "/dev/null" {
			return path.Clean(dir), true
		}
	}
	return "", false
}

type reachRelease struct {
	mains   []reachShipped
	scripts []reachScript
	starts  []reachShellStart
}

type reachShellCall struct {
	words      []string
	fixed      []bool
	raw        []string
	line       int
	col        int
	offset     int
	end        int
	dir        string
	program    int
	background bool
	anchor     string
	anchored   string
}

func reachShellCalls(script, dir string) ([]reachShellCall, error) {
	return reachShellCallsIn(script, dir, reachShellScope{})
}

type reachShellScope struct {
	root    string
	self    string
	anchors map[string]string
	local   func(string) string
}

func reachShellCallsIn(script, dir string, scope reachShellScope) ([]reachShellCall, error) {
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(script), "")
	if err != nil {
		return nil, err
	}
	var calls []reachShellCall
	values := map[string]string{}
	decls := map[string]*syntax.FuncDecl{}
	declare := func(f *syntax.File) {
		syntax.Walk(f, func(n syntax.Node) bool {
			if decl, ok := n.(*syntax.FuncDecl); ok && decl.Name != nil && decl.Body != nil {
				decls[decl.Name.Value] = decl
			}
			return true
		})
	}
	declare(file)
	index, computing := map[string]int{}, map[string]bool{}
	var programOf func(name string) (int, bool)
	programOf = func(name string) (int, bool) {
		decl, ok := decls[name]
		if !ok {
			return 0, false
		}
		if at, ok := index[name]; ok {
			return at, true
		}
		if computing[name] {
			return -1, true
		}
		computing[name] = true
		at := reachFunctionProgram(decl, programOf)
		delete(computing, name)
		index[name] = at
		return at, true
	}
	var word func(w *syntax.Word) (string, bool)
	word = func(w *syntax.Word) (string, bool) {
		var text strings.Builder
		var part func(p syntax.WordPart) bool
		part = func(p syntax.WordPart) bool {
			switch p := p.(type) {
			case *syntax.Lit:
				text.WriteString(p.Value)
			case *syntax.SglQuoted:
				text.WriteString(p.Value)
			case *syntax.DblQuoted:
				for _, inner := range p.Parts {
					if !part(inner) {
						return false
					}
				}
			case *syntax.ParamExp:
				value, ok := values[p.Param.Value]
				if !ok || p.Repl != nil || p.Index != nil || p.Slice != nil || p.Length || p.Excl {
					return false
				}
				if p.Exp != nil {
					if value, ok = reachTrim(value, p.Exp, word); !ok {
						return false
					}
				}
				text.WriteString(value)
			default:
				return false
			}
			return true
		}
		for _, p := range w.Parts {
			if !part(p) {
				return "", false
			}
		}
		return text.String(), true
	}
	var stmts func(list []*syntax.Stmt, dir string) string
	var command func(cmd syntax.Command, dir string) string
	substitutions := func(node syntax.Node, dir string) {
		if node == nil || reflect.ValueOf(node).IsNil() {
			return
		}
		syntax.Walk(node, func(n syntax.Node) bool {
			switch n := n.(type) {
			case *syntax.CmdSubst:
				stmts(n.Stmts, dir)
				return false
			case *syntax.ProcSubst:
				stmts(n.Stmts, dir)
				return false
			}
			return true
		})
	}
	anchored := func(w *syntax.Word) (string, string) {
		parts := w.Parts
		if len(parts) > 0 {
			if quoted, ok := parts[0].(*syntax.DblQuoted); ok {
				parts = append(slices.Clone(quoted.Parts), parts[1:]...)
			}
		}
		if len(parts) < 2 {
			return "", ""
		}
		p, ok := parts[0].(*syntax.ParamExp)
		if !ok || p.Param == nil || p.Exp != nil || p.Repl != nil || p.Index != nil || p.Slice != nil || p.Length || p.Excl {
			return "", ""
		}
		if _, set := values[p.Param.Value]; set {
			return "", ""
		}
		rest, ok := word(&syntax.Word{Parts: parts[1:]})
		if !ok || !strings.HasPrefix(rest, "/") || path.Clean(rest[1:]) == "." {
			return "", ""
		}
		return p.Param.Value, path.Clean(rest[1:])
	}
	sourced := func(w *syntax.Word, dir string) string {
		if scope.root == "" {
			return ""
		}
		local := scope.local
		if local == nil {
			local = path.Clean
		}
		if text, ok := word(w); ok {
			if path.IsAbs(text) {
				return ""
			}
			return reachJoin(dir, text)
		}
		if name, rest := anchored(w); name != "" {
			if base, ok := scope.anchors[name]; ok {
				return local(path.Join(base, rest))
			}
			return ""
		}
		if rest, ok := reachOwnDir(w, word); ok && scope.self != "" {
			return path.Join(path.Dir(scope.self), rest)
		}
		return ""
	}
	stmts = func(list []*syntax.Stmt, dir string) string {
		for _, s := range list {
			if s.Cmd != nil {
				first, before := len(calls), dir
				dir = command(s.Cmd, dir)
				for _, redirect := range s.Redirs {
					substitutions(redirect.Word, before)
					substitutions(redirect.Hdoc, before)
				}
				for i := first; s.Background && i < len(calls); i++ {
					calls[i].background = true
				}
			}
		}
		return dir
	}
	command = func(cmd syntax.Command, dir string) string {
		switch c := cmd.(type) {
		case *syntax.CallExpr:
			inWords := func() {
				for _, assign := range c.Assigns {
					substitutions(assign.Value, dir)
					substitutions(assign.Array, dir)
				}
				for _, arg := range c.Args {
					substitutions(arg, dir)
				}
			}
			if len(c.Args) == 0 {
				inWords()
				for _, assign := range c.Assigns {
					if assign.Value == nil || assign.Name == nil {
						continue
					}
					if value, ok := word(assign.Value); ok {
						values[assign.Name.Value] = value
					} else {
						delete(values, assign.Name.Value)
					}
				}
				return dir
			}
			call := reachShellCall{line: int(c.Pos().Line()), col: int(c.Pos().Col()), offset: int(c.Pos().Offset()), end: int(c.End().Offset()), dir: dir}
			call.anchor, call.anchored = anchored(c.Args[0])
			for _, arg := range c.Args {
				text, ok := word(arg)
				call.words = append(call.words, text)
				call.fixed = append(call.fixed, ok)
				call.raw = append(call.raw, script[arg.Pos().Offset():arg.End().Offset()])
			}
			if call.fixed[0] {
				if at, ok := programOf(call.words[0]); ok {
					call.program = at
				}
				if (call.words[0] == "." || call.words[0] == "source") && len(c.Args) > 1 {
					if p := sourced(c.Args[1], dir); p != "" {
						data, err := os.ReadFile(filepath.Join(scope.root, filepath.FromSlash(p)))
						if err == nil {
							if f, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(bytes.NewReader(data), p); err == nil {
								declare(f)
								clear(index)
							}
						}
					}
				}
			}
			calls = append(calls, call)
			inWords()
			if call.words[0] == "cd" && len(call.words) == 2 && call.fixed[1] {
				return reachJoin(dir, call.words[1])
			}
		case *syntax.BinaryCmd:
			after := command(c.X.Cmd, dir)
			if c.Op == syntax.AndStmt {
				return command(c.Y.Cmd, after)
			}
			command(c.Y.Cmd, dir)
		case *syntax.Subshell:
			stmts(c.Stmts, dir)
		case *syntax.Block:
			return stmts(c.Stmts, dir)
		case *syntax.IfClause:
			for clause := c; clause != nil; clause = clause.Else {
				stmts(clause.Cond, dir)
				stmts(clause.Then, dir)
			}
		case *syntax.WhileClause:
			stmts(c.Cond, dir)
			stmts(c.Do, dir)
		case *syntax.ForClause:
			if iter, ok := c.Loop.(*syntax.WordIter); ok {
				for _, item := range iter.Items {
					substitutions(item, dir)
				}
			}
			if iter, ok := c.Loop.(*syntax.WordIter); ok && len(iter.Items) > 0 {
				var items []string
				for _, item := range iter.Items {
					text, ok := word(item)
					if !ok {
						items = nil
						break
					}
					items = append(items, text)
				}
				if items != nil {
					for _, item := range items {
						values[iter.Name.Value] = item
						stmts(c.Do, dir)
					}
					delete(values, iter.Name.Value)
					break
				}
			}
			stmts(c.Do, dir)
		case *syntax.CaseClause:
			substitutions(c.Word, dir)
			for _, item := range c.Items {
				stmts(item.Stmts, dir)
			}
		case *syntax.DeclClause:
			for _, assign := range c.Args {
				substitutions(assign.Value, dir)
				substitutions(assign.Array, dir)
			}
		case *syntax.TestClause:
			substitutions(c.X, dir)
		case *syntax.ArithmCmd:
			substitutions(c.X, dir)
		case *syntax.FuncDecl:
			if c.Body != nil && c.Body.Cmd != nil {
				command(c.Body.Cmd, dir)
			}
		case *syntax.TimeClause:
			if c.Stmt != nil && c.Stmt.Cmd != nil {
				command(c.Stmt.Cmd, dir)
			}
		}
		return dir
	}
	stmts(file.Stmts, dir)
	return calls, nil
}

func reachFunctionProgram(decl *syntax.FuncDecl, programOf func(string) (int, bool)) int {
	list := []*syntax.Stmt{decl.Body}
	switch body := decl.Body.Cmd.(type) {
	case *syntax.Block:
		list = body.Stmts
	case *syntax.Subshell:
		list = body.Stmts
	}
	shifts := 0
	for _, s := range list {
		if n, ok := reachShift(s); ok {
			if n < 0 {
				return -1
			}
			shifts += n
			continue
		}
		at := -1
		syntax.Walk(s, func(node syntax.Node) bool {
			if at >= 0 {
				return false
			}
			switch n := node.(type) {
			case *syntax.FuncDecl:
				return false
			case *syntax.CallExpr:
				if len(n.Args) == 0 {
					return true
				}
				if reachAllArgs(n.Args[0]) {
					at = 1
					return false
				}
				name, ok := reachLiteral(n.Args[0])
				if !ok {
					return true
				}
				if p, ok := programOf(name); ok && p >= 1 {
					for j := 1; j < len(n.Args) && j <= p; j++ {
						if reachAllArgs(n.Args[j]) {
							at = 1 + p - j
							return false
						}
					}
				}
			}
			return true
		})
		if at >= 0 {
			return shifts + at
		}
	}
	return -1
}

func reachShift(s *syntax.Stmt) (int, bool) {
	call, ok := s.Cmd.(*syntax.CallExpr)
	if !ok || len(call.Args) == 0 {
		return 0, false
	}
	if name, ok := reachLiteral(call.Args[0]); !ok || name != "shift" {
		return 0, false
	}
	if len(call.Args) == 1 {
		return 1, true
	}
	text, ok := reachLiteral(call.Args[1])
	n, err := strconv.Atoi(text)
	if !ok || err != nil || len(call.Args) > 2 {
		return -1, true
	}
	return n, true
}

func reachAllArgs(w *syntax.Word) bool {
	parts := w.Parts
	if len(parts) == 1 {
		if quoted, ok := parts[0].(*syntax.DblQuoted); ok {
			parts = quoted.Parts
		}
	}
	if len(parts) != 1 {
		return false
	}
	p, ok := parts[0].(*syntax.ParamExp)
	return ok && p.Param != nil && p.Param.Value == "@" && p.Exp == nil && p.Repl == nil && p.Index == nil && p.Slice == nil && !p.Length && !p.Excl
}

func reachLiteral(w *syntax.Word) (string, bool) {
	var text strings.Builder
	for _, part := range w.Parts {
		lit, ok := part.(*syntax.Lit)
		if !ok {
			return "", false
		}
		text.WriteString(lit.Value)
	}
	return text.String(), len(w.Parts) > 0
}

func reachOwnDir(w *syntax.Word, word func(*syntax.Word) (string, bool)) (string, bool) {
	parts := w.Parts
	if len(parts) > 0 {
		if quoted, ok := parts[0].(*syntax.DblQuoted); ok {
			parts = append(slices.Clone(quoted.Parts), parts[1:]...)
		}
	}
	if len(parts) < 2 {
		return "", false
	}
	subst, ok := parts[0].(*syntax.CmdSubst)
	if !ok || len(subst.Stmts) != 1 {
		return "", false
	}
	call, ok := subst.Stmts[0].Cmd.(*syntax.CallExpr)
	if !ok || len(call.Args) < 2 || len(subst.Stmts[0].Redirs) > 0 {
		return "", false
	}
	args := call.Args
	if name, ok := reachLiteral(args[0]); !ok || name != "dirname" {
		return "", false
	}
	args = args[1:]
	if dash, ok := reachLiteral(args[0]); ok && dash == "--" {
		args = args[1:]
	}
	if len(args) != 1 {
		return "", false
	}
	inner := args[0].Parts
	if len(inner) == 1 {
		if quoted, ok := inner[0].(*syntax.DblQuoted); ok {
			inner = quoted.Parts
		}
	}
	if len(inner) != 1 {
		return "", false
	}
	p, ok := inner[0].(*syntax.ParamExp)
	if !ok || p.Param == nil || p.Exp != nil || p.Repl != nil || p.Slice != nil || p.Length || p.Excl {
		return "", false
	}
	switch p.Param.Value {
	case "0":
		if p.Index != nil {
			return "", false
		}
	case "BASH_SOURCE":
		if p.Index != nil {
			index, ok := p.Index.(*syntax.Word)
			if !ok {
				return "", false
			}
			if text, ok := reachLiteral(index); !ok || text != "0" {
				return "", false
			}
		}
	default:
		return "", false
	}
	rest, ok := word(&syntax.Word{Parts: parts[1:]})
	if !ok || !strings.HasPrefix(rest, "/") || path.Clean(rest[1:]) == "." {
		return "", false
	}
	return path.Clean(rest[1:]), true
}

func reachTrim(value string, exp *syntax.Expansion, word func(*syntax.Word) (string, bool)) (string, bool) {
	pattern := ""
	if exp.Word != nil {
		var ok bool
		if pattern, ok = word(exp.Word); !ok {
			return "", false
		}
	}
	match := func(s string) bool {
		ok, err := path.Match(pattern, s)
		return err == nil && ok
	}
	switch exp.Op {
	case syntax.RemSmallPrefix:
		for i := 0; i <= len(value); i++ {
			if match(value[:i]) {
				return value[i:], true
			}
		}
	case syntax.RemLargePrefix:
		for i := len(value); i >= 0; i-- {
			if match(value[:i]) {
				return value[i:], true
			}
		}
	case syntax.RemSmallSuffix:
		for i := len(value); i >= 0; i-- {
			if match(value[i:]) {
				return value[:i], true
			}
		}
	case syntax.RemLargeSuffix:
		for i := 0; i <= len(value); i++ {
			if match(value[i:]) {
				return value[:i], true
			}
		}
	default:
		return "", false
	}
	return value, true
}

func reachJoin(dir, target string) string {
	if path.IsAbs(target) {
		return path.Clean(target)
	}
	return path.Join(dir, target)
}

var reachGoBuildValueFlags = map[string]bool{
	"C": true, "o": true, "p": true, "asmflags": true, "buildmode": true, "compiler": true, "gccgoflags": true,
	"gcflags": true, "installsuffix": true, "ldflags": true, "mod": true, "modfile": true, "overlay": true,
	"pgo": true, "pkgdir": true, "tags": true, "toolexec": true, "covermode": true, "coverpkg": true, "exec": true,
}

func reachGoCommand(call reachShellCall) (string, []string) {
	words, fixed := call.words, call.fixed
	start := slices.IndexFunc(words, func(w string) bool { return path.Base(w) == "go" })
	if start < 0 || !fixed[start] || (start > 0 && (words[0] == "echo" || words[0] == "printf")) {
		return "", nil
	}
	dir := call.dir
	i := start + 1
	flags := func(apply func(name, value string)) {
		for i < len(words) && fixed[i] && strings.HasPrefix(words[i], "-") {
			name, value, hasValue := strings.Cut(strings.TrimLeft(words[i], "-"), "=")
			i++
			if !hasValue && reachGoBuildValueFlags[name] && i < len(words) {
				value = words[i]
				if !fixed[i] {
					value = ""
				}
				i++
			}
			apply(name, value)
		}
	}
	moveDir := func(name, value string) {
		if name == "C" && value != "" {
			dir = reachJoin(dir, value)
		}
	}
	flags(moveDir)
	if i >= len(words) || !fixed[i] {
		return "", nil
	}
	verb := words[i]
	if verb != "build" && verb != "run" && verb != "install" {
		return "", nil
	}
	i++
	flags(moveDir)
	var dirs []string
	for ; i < len(words); i++ {
		if !fixed[i] || !(words[i] == "." || strings.HasPrefix(words[i], "./") || strings.HasPrefix(words[i], "../")) {
			if verb == "run" {
				break
			}
			continue
		}
		dirs = append(dirs, reachJoin(dir, words[i]))
		if verb == "run" {
			break
		}
	}
	return verb, dirs
}

func reachYAML(n *yaml.Node) *yaml.Node {
	for n != nil && n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	return n
}

func reachYAMLGet(n *yaml.Node, key string) *yaml.Node {
	n = reachYAML(n)
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	var merged *yaml.Node
	for i := 0; i+1 < len(n.Content); i += 2 {
		switch n.Content[i].Value {
		case key:
			return reachYAML(n.Content[i+1])
		case "<<":
			merged = n.Content[i+1]
		}
	}
	if merged != nil {
		return reachYAMLGet(merged, key)
	}
	return nil
}

func reachYAMLText(n *yaml.Node) string {
	if n = reachYAML(n); n != nil && n.Kind == yaml.ScalarNode {
		return n.Value
	}
	return ""
}

func reachYAMLList(n *yaml.Node) []*yaml.Node {
	n = reachYAML(n)
	if n == nil {
		return nil
	}
	if n.Kind == yaml.SequenceNode {
		var items []*yaml.Node
		for _, item := range n.Content {
			items = append(items, reachYAML(item))
		}
		return items
	}
	return []*yaml.Node{n}
}

func reachScriptLine(n *yaml.Node) int {
	if n.Style == yaml.LiteralStyle || n.Style == yaml.FoldedStyle {
		return n.Line + 1
	}
	return n.Line
}

func reachReleases(root string) (reachRelease, error) {
	var release reachRelease
	files, err := filepath.Glob(filepath.Join(root, ".github", "workflows", "release*.y*ml"))
	if err != nil {
		return release, err
	}
	slices.Sort(files)
	var queue []string
	for _, file := range files {
		queue = append(queue, filepath.ToSlash(reachMust(filepath.Rel(root, file))))
	}
	read := map[string]bool{}
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		if read[name] {
			continue
		}
		read[name] = true
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
		if err != nil {
			return release, err
		}
		var doc yaml.Node
		if err := yaml.Unmarshal(data, &doc); err != nil {
			return release, fmt.Errorf("%s: %w", name, err)
		}
		if len(doc.Content) == 0 {
			continue
		}
		jobs := reachYAMLGet(doc.Content[0], "jobs")
		if jobs == nil || jobs.Kind != yaml.MappingNode {
			continue
		}
		job := map[string]*yaml.Node{}
		var order []string
		for i := 0; i+1 < len(jobs.Content); i += 2 {
			job[jobs.Content[i].Value] = reachYAML(jobs.Content[i+1])
			order = append(order, jobs.Content[i].Value)
		}
		ships := map[string]bool{}
		var mark func(string)
		mark = func(id string) {
			if ships[id] || job[id] == nil {
				return
			}
			ships[id] = true
			for _, need := range reachYAMLList(reachYAMLGet(job[id], "needs")) {
				mark(reachYAMLText(need))
			}
		}
		for _, id := range order {
			permissions := reachYAMLGet(job[id], "permissions")
			if reachYAMLText(permissions) == "write-all" || reachYAMLText(reachYAMLGet(permissions, "contents")) == "write" || reachYAMLText(reachYAMLGet(permissions, "packages")) == "write" {
				mark(id)
			}
		}
		for _, id := range order {
			if !ships[id] {
				continue
			}
			if called := reachYAMLText(reachYAMLGet(job[id], "uses")); strings.HasPrefix(called, "./") {
				queue = append(queue, path.Clean(called))
				continue
			}
			found, err := reachJob(root, name, id, job[id])
			if err != nil {
				return release, err
			}
			release.mains = append(release.mains, found.mains...)
			release.scripts = append(release.scripts, found.scripts...)
			release.starts = append(release.starts, found.starts...)
		}
	}
	return release, nil
}

func reachMust[T any](value T, err error) T {
	if err != nil {
		panic(err)
	}
	return value
}

func reachJob(root, workflow, id string, job *yaml.Node) (reachRelease, error) {
	var found reachRelease
	var checkouts []string
	local := func(p string) string {
		p = path.Clean(p)
		for _, prefix := range checkouts {
			if p == prefix {
				return "."
			}
			if rest, ok := strings.CutPrefix(p, prefix+"/"); ok {
				return rest
			}
		}
		return p
	}
	reading := map[string]bool{}
	scriptOf := func(call reachShellCall, anchors map[string]string) (string, string) {
		for _, started := range reachShellPrograms(call) {
			script, word := "", started.raw
			switch {
			case started.open:
				if base, ok := anchors[call.anchor]; ok && call.anchor != "" && started.raw == call.raw[0] {
					script = local(path.Join(base, call.anchored))
				}
			case !path.IsAbs(started.words[0]) && strings.Contains(started.words[0], "/"):
				script = reachJoin(call.dir, started.words[0])
			case path.Base(started.words[0]) == "bash" || path.Base(started.words[0]) == "sh":
				for k := 1; k < len(started.words) && started.words[k] != "-c"; k++ {
					if strings.HasPrefix(started.words[k], "-") {
						continue
					}
					if operand := started.words[k]; started.fixed[k] && !path.IsAbs(operand) && strings.Contains(operand, "/") {
						script, word = reachJoin(call.dir, operand), ""
					}
					break
				}
			}
			if script == "" {
				continue
			}
			if data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(script))); err == nil && reachShellScript(data) && !reachExcluded(script) {
				return script, word
			}
		}
		return "", ""
	}
	var follow func(script, dir string, anchors map[string]string, via, owner string, by reachSite, chain []string) bool
	follow = func(script, dir string, anchors map[string]string, via, owner string, by reachSite, chain []string) bool {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(script)))
		if err != nil {
			return false
		}
		inner, err := reachShellCallsIn(string(data), dir, reachShellScope{root: root, self: script, anchors: anchors, local: local})
		if err != nil {
			return false
		}
		for _, call := range inner {
			start := reachShellStart{call: call, file: script, line: call.line, col: call.col, expr: string(data[call.offset:call.end]),
				starter: "thing:outside|github-actions", why: via}
			verb, dirs := reachGoCommand(call)
			for _, d := range dirs {
				site := reachSite{File: script, Line: call.line, Why: fmt.Sprintf("%s runs go %s on %s", script, verb, d)}
				found.mains = append(found.mains, reachShipped{dir: d, how: "release", site: site, by: reachSite{File: by.File, Line: by.Line, Why: owner}})
			}
			if next, word := scriptOf(call, anchors); next != "" && !slices.Contains(chain, next) && len(chain) < 8 {
				if follow(next, call.dir, anchors, fmt.Sprintf("%s, which runs %s (%s:%d)", via, next, script, call.line),
					fmt.Sprintf("%s, which runs %s", owner, next), by, append(slices.Clone(chain), next)) {
					start.followed = word
				}
			}
			found.starts = append(found.starts, start)
		}
		return true
	}
	var steps func(file string, list []*yaml.Node, defaultDir string, anchors map[string]string, runs string) error
	steps = func(file string, list []*yaml.Node, defaultDir string, anchors map[string]string, runs string) error {
		text, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(file)))
		if err != nil {
			return err
		}
		lines := strings.Split(string(text), "\n")
		for _, step := range list {
			uses := reachYAMLText(reachYAMLGet(step, "uses"))
			with := reachYAMLGet(step, "with")
			switch {
			case strings.HasPrefix(uses, "actions/checkout@"):
				if p := reachYAMLText(reachYAMLGet(with, "path")); p != "" {
					checkouts = append(checkouts, path.Clean(p))
				}
			case strings.HasPrefix(uses, "docker/build-push-action@"):
				context := reachYAMLText(reachYAMLGet(with, "context"))
				if context == "" {
					context = "."
				}
				dockerfile := reachYAMLText(reachYAMLGet(with, "file"))
				if dockerfile == "" {
					dockerfile = path.Join(context, "Dockerfile")
				}
				line := reachYAML(reachYAMLGet(with, "file"))
				at := reachYAML(step).Line
				if line != nil {
					at = line.Line
				}
				by := reachSite{File: file, Line: at, Why: fmt.Sprintf("%s builds the image from %s", runs, local(dockerfile))}
				image, err := reachDockerfile(root, local(dockerfile), local(context), reachYAMLText(reachYAMLGet(with, "target")), by)
				if err != nil {
					return err
				}
				found.mains = append(found.mains, image.mains...)
				found.scripts = append(found.scripts, image.scripts...)
				found.starts = append(found.starts, image.starts...)
			case strings.HasPrefix(uses, "./"):
				action := path.Clean(uses)
				dir := local(action)
				name, doc, err := reachAction(root, dir)
				if err != nil {
					return err
				}
				if doc == nil || reading[dir] || reachYAMLText(reachYAMLGet(reachYAMLGet(doc, "runs"), "using")) != "composite" {
					break
				}
				reading[dir] = true
				err = steps(name, reachYAMLList(reachYAMLGet(reachYAMLGet(doc, "runs"), "steps")), "",
					map[string]string{"GITHUB_WORKSPACE": ".", "GITHUB_ACTION_PATH": action},
					fmt.Sprintf("%s uses %s (%s:%d), which", runs, dir, file, reachYAML(step).Line))
				reading[dir] = false
				if err != nil {
					return err
				}
			}
			run := reachYAMLGet(step, "run")
			if run == nil || run.Kind != yaml.ScalarNode {
				continue
			}
			dir := reachYAMLText(reachYAMLGet(step, "working-directory"))
			if dir == "" {
				dir = defaultDir
			}
			if dir == "" {
				dir = "."
			}
			calls, err := reachShellCallsIn(run.Value, local(dir), reachShellScope{root: root, anchors: anchors, local: local})
			if err != nil {
				continue
			}
			for _, call := range calls {
				stepSite := reachSite{File: file, Line: reachScriptLine(run) + call.line - 1}
				col := run.Column + call.col - 1
				switch {
				case run.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0:
					valueLines := strings.Split(run.Value, "\n")
					inner := 0
					if call.line >= 1 && call.line <= len(valueLines) {
						inner = len(valueLines[call.line-1]) - len(strings.TrimLeft(valueLines[call.line-1], " "))
					}
					col = reachIndent(lines, stepSite.Line) - inner + call.col
				case run.Style&(yaml.SingleQuotedStyle|yaml.DoubleQuotedStyle) != 0 && call.line == 1:
					col = run.Column + call.col
				}
				start := reachShellStart{call: call, file: file, line: stepSite.Line, col: col, expr: run.Value[call.offset:call.end],
					starter: "thing:outside|github-actions", why: runs + " runs it"}
				verb, dirs := reachGoCommand(call)
				for _, d := range dirs {
					site := stepSite
					site.Why = fmt.Sprintf("%s runs go %s on %s", runs, verb, d)
					found.mains = append(found.mains, reachShipped{dir: d, how: "release", site: site, by: site})
				}
				if script, word := scriptOf(call, anchors); script != "" {
					if follow(script, call.dir, anchors, fmt.Sprintf("%s runs %s (%s:%d)", runs, script, file, stepSite.Line),
						fmt.Sprintf("%s runs %s", runs, script), stepSite, []string{script}) {
						start.followed = word
					}
				}
				found.starts = append(found.starts, start)
			}
		}
		return nil
	}
	defaultDir := reachYAMLText(reachYAMLGet(reachYAMLGet(reachYAMLGet(job, "defaults"), "run"), "working-directory"))
	err := steps(workflow, reachYAMLList(reachYAMLGet(job, "steps")), defaultDir, map[string]string{"GITHUB_WORKSPACE": "."}, fmt.Sprintf("%s job %s", workflow, id))
	return found, err
}

func reachAction(root, dir string) (string, *yaml.Node, error) {
	for _, file := range []string{"action.yml", "action.yaml"} {
		name := path.Join(dir, file)
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", nil, err
		}
		var doc yaml.Node
		if err := yaml.Unmarshal(data, &doc); err != nil {
			return "", nil, fmt.Errorf("%s: %w", name, err)
		}
		if len(doc.Content) == 0 {
			return "", nil, nil
		}
		return name, reachYAML(doc.Content[0]), nil
	}
	return "", nil, nil
}

type reachStage struct {
	name    string
	base    string
	deps    []string
	workdir string
	copies  []reachCopy
	builds  []reachBuild
	paths   []reachEnvPath
	entries []reachEntryWord
	hooks   []reachHookDir
}

type reachEnvPath struct {
	value string
	line  int
}

type reachEntryWord struct {
	instruction, word string
	line              int
	calls             []reachShellCall
	text              string
}

type reachHookDir struct {
	dir  string
	line int
}

type reachCopy struct {
	sources []string
	dest    string
	line    int
}

type reachBuild struct {
	dir  string
	verb string
	line int
}

func reachDockerfile(root, file, context, target string, by reachSite) (reachRelease, error) {
	var found reachRelease
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(file)))
	if err != nil {
		if os.IsNotExist(err) {
			return found, nil
		}
		return found, err
	}
	parsed, err := parser.Parse(bytes.NewReader(data))
	if err != nil {
		return found, fmt.Errorf("%s: %w", file, err)
	}
	lines := strings.SplitAfter(string(data), "\n")
	var stages []*reachStage
	byName := map[string]*reachStage{}
	for _, node := range parsed.AST.Children {
		instruction := strings.ToLower(node.Value)
		if instruction == "from" {
			stage := &reachStage{workdir: "/"}
			var args []string
			for n := node.Next; n != nil; n = n.Next {
				args = append(args, n.Value)
			}
			if len(args) > 0 {
				stage.base = args[0]
			}
			if len(args) == 3 && strings.EqualFold(args[1], "as") {
				stage.name = strings.ToLower(args[2])
			}
			if base := byName[strings.ToLower(stage.base)]; base != nil {
				stage.workdir = base.workdir
			}
			stages = append(stages, stage)
			if stage.name != "" {
				byName[stage.name] = stage
			}
			continue
		}
		if len(stages) == 0 {
			continue
		}
		stage := stages[len(stages)-1]
		var flagFrom []string
		for _, flag := range node.Flags {
			if value, ok := strings.CutPrefix(flag, "--from="); ok {
				flagFrom = append(flagFrom, value)
			}
			if value, ok := strings.CutPrefix(flag, "--mount="); ok {
				for _, field := range strings.Split(value, ",") {
					if from, ok := strings.CutPrefix(field, "from="); ok {
						flagFrom = append(flagFrom, from)
					}
				}
			}
		}
		stage.deps = append(stage.deps, flagFrom...)
		switch instruction {
		case "workdir":
			if node.Next != nil && !strings.Contains(node.Next.Value, "$") {
				stage.workdir = reachJoin(stage.workdir, node.Next.Value)
			}
		case "copy", "add":
			if len(flagFrom) > 0 && strings.HasPrefix(node.Flags[0], "--from=") || slices.ContainsFunc(node.Flags, func(f string) bool { return strings.HasPrefix(f, "--from=") }) {
				continue
			}
			var args []string
			for n := node.Next; n != nil; n = n.Next {
				args = append(args, n.Value)
			}
			if len(args) < 2 {
				continue
			}
			dest := args[len(args)-1]
			if !path.IsAbs(dest) {
				dest = reachJoin(stage.workdir, dest) + map[bool]string{true: "/"}[strings.HasSuffix(dest, "/") || dest == "." || dest == "./"]
			}
			stage.copies = append(stage.copies, reachCopy{sources: args[:len(args)-1], dest: dest, line: node.StartLine})
		case "env":
			for n := node.Next; n != nil && n.Next != nil; n = n.Next.Next.Next {
				if n.Value == "PATH" {
					stage.paths = append(stage.paths, reachEnvPath{value: n.Next.Value, line: node.StartLine})
				}
				if n.Next.Next == nil {
					break
				}
			}
		case "entrypoint", "cmd":
			word := ""
			var calls []reachShellCall
			if node.Attributes["json"] {
				call := reachShellCall{line: 1, col: 1}
				for n := node.Next; n != nil; n = n.Next {
					call.words, call.fixed, call.raw = append(call.words, n.Value), append(call.fixed, true), append(call.raw, n.Value)
				}
				if len(call.words) > 0 {
					word, calls = call.words[0], []reachShellCall{call}
				}
			} else if node.Next != nil {
				if parsed, err := reachShellCalls(node.Next.Value, stage.workdir); err == nil && len(parsed) > 0 {
					calls = parsed
					if parsed[0].fixed[0] {
						word = parsed[0].words[0]
					}
				}
			}
			if strings.Contains(word, "/") {
				word = reachJoin(stage.workdir, word)
			}
			if word != "" || len(calls) > 0 {
				stage.entries = append(stage.entries, reachEntryWord{instruction: strings.ToUpper(instruction), word: word, line: node.StartLine, calls: calls, text: node.Original})
			}
		case "run":
			if node.Attributes["json"] || node.Next == nil {
				continue
			}
			script, offset := reachRunScript(lines, node)
			calls, err := reachShellCalls(script, stage.workdir)
			if err != nil {
				calls, err = reachShellCalls(node.Next.Value, stage.workdir)
				offset = -1
				if err != nil {
					continue
				}
			}
			for _, call := range calls {
				verb, dirs := reachGoCommand(call)
				line := node.StartLine
				if offset >= 0 {
					line = node.StartLine + call.line - 1
				}
				for _, d := range dirs {
					stage.builds = append(stage.builds, reachBuild{dir: d, verb: verb, line: line})
				}
				if dir, ok := reachHookSetting(call, false); ok {
					stage.hooks = append(stage.hooks, reachHookDir{dir: dir, line: line})
				}
			}
		}
	}
	if len(stages) == 0 {
		return found, nil
	}
	final := stages[len(stages)-1]
	if target != "" {
		if stage := byName[strings.ToLower(target)]; stage != nil {
			final = stage
		}
	}
	in := map[*reachStage]bool{}
	var include func(*reachStage)
	include = func(stage *reachStage) {
		if stage == nil || in[stage] {
			return
		}
		in[stage] = true
		include(byName[strings.ToLower(stage.base)])
		for _, dep := range stage.deps {
			include(byName[strings.ToLower(dep)])
		}
	}
	include(final)
	chain := func(stage *reachStage) []*reachStage {
		var list []*reachStage
		for s := stage; s != nil && !slices.Contains(list, s); s = byName[strings.ToLower(s.base)] {
			list = append(list, s)
		}
		return list
	}
	image := chain(final)
	for _, stage := range stages {
		if !in[stage] {
			continue
		}
		for _, build := range stage.builds {
			source, ok := reachImagePath(root, context, chain(stage), build.dir)
			if !ok {
				continue
			}
			site := reachSite{File: file, Line: build.line, Why: fmt.Sprintf("go %s of %s in the image %s builds", build.verb, source, file)}
			found.mains = append(found.mains, reachShipped{dir: source, how: "image", site: site, by: by})
		}
		if !slices.Contains(image, stage) {
			continue
		}
		for _, copy := range stage.copies {
			for _, source := range copy.sources {
				from := path.Clean(path.Join(context, source))
				_ = filepath.WalkDir(filepath.Join(root, filepath.FromSlash(from)), func(name string, entry fs.DirEntry, err error) error {
					if err != nil || entry.IsDir() {
						return nil
					}
					repoPath := filepath.ToSlash(reachMust(filepath.Rel(root, name)))
					if reachExcluded(repoPath) {
						return nil
					}
					data, err := os.ReadFile(name)
					if err != nil || !reachShellScript(data) {
						return nil
					}
					dest := copy.dest
					switch {
					case repoPath != from:
						dest = path.Join(copy.dest, strings.TrimPrefix(repoPath, from+"/"))
					case strings.HasSuffix(copy.dest, "/") || len(copy.sources) > 1:
						dest = path.Join(copy.dest, path.Base(repoPath))
					}
					dest = path.Clean(dest)
					found.scripts = append(found.scripts, reachScript{file: repoPath, dest: dest, image: file + "#" + target,
						by: reachSite{File: file, Line: copy.line, Why: fmt.Sprintf("%s:%d copies %s to %s in the image", file, copy.line, repoPath, dest)}})
					return nil
				})
			}
		}
	}
	found.starts = append(found.starts, reachScriptRuns(file, file+"#"+target, image, found.scripts)...)
	return found, nil
}

func reachScriptRuns(file, key string, image []*reachStage, scripts []reachScript) []reachShellStart {
	type onPath struct {
		dir  string
		line int
	}
	var dirs []onPath
	var entry, cmd *reachEntryWord
	var hooks []reachHookDir
	for i := len(image) - 1; i >= 0; i-- {
		for _, set := range image[i].paths {
			var next []onPath
			for _, dir := range strings.Split(strings.Trim(set.value, `"'`), ":") {
				switch {
				case dir == "$PATH" || dir == "${PATH}":
					next = append(next, dirs...)
				case path.IsAbs(dir):
					next = append(next, onPath{path.Clean(dir), set.line})
				}
			}
			dirs = next
		}
		for k := range image[i].entries {
			if e := &image[i].entries[k]; e.instruction == "ENTRYPOINT" {
				entry = e
			} else {
				cmd = e
			}
		}
		hooks = append(hooks, image[i].hooks...)
	}
	at := func(dir string) int {
		return slices.IndexFunc(dirs, func(d onPath) bool { return d.dir == dir })
	}
	first := map[string]int{}
	for _, s := range scripts {
		if i := at(path.Dir(s.dest)); i >= 0 {
			if was, ok := first[path.Base(s.dest)]; !ok || i < was {
				first[path.Base(s.dest)] = i
			}
		}
	}
	for k := range scripts {
		s := &scripts[k]
		name, dir := path.Base(s.dest), path.Dir(s.dest)
		if i := at(dir); i >= 0 && first[name] == i {
			s.runs = &reachSite{File: file, Line: dirs[i].line, Why: fmt.Sprintf("%s:%d puts %s on PATH, so running %s runs it", file, dirs[i].line, dir, name)}
			s.starter = "thing:outside|path-shim:" + name
			continue
		}
		for _, e := range []*reachEntryWord{entry, cmd} {
			if e != nil && e.word == s.dest {
				s.runs = &reachSite{File: file, Line: e.line, Why: fmt.Sprintf("%s:%d: the image's %s runs %s", file, e.line, e.instruction, s.dest)}
				s.starter = "thing:outside|container-runtime"
				break
			}
		}
		for _, h := range hooks {
			if s.runs == nil && h.dir == dir && reachGitHooks[name] {
				s.runs = &reachSite{File: file, Line: h.line, Why: fmt.Sprintf("%s:%d makes %s git's hook path, so git runs it as its %s hook", file, h.line, dir, name)}
				s.starter = "thing:outside|git"
			}
		}
	}
	var starts []reachShellStart
	for _, e := range []*reachEntryWord{entry, cmd} {
		if e == nil {
			continue
		}
		for _, call := range e.calls {
			starts = append(starts, reachShellStart{call: call, file: file, line: e.line, col: 1, expr: e.text, image: key,
				starter: "thing:outside|container-runtime", why: fmt.Sprintf("the image's %s (%s:%d)", e.instruction, file, e.line)})
		}
		break
	}
	return starts
}

func reachRunScript(lines []string, node *parser.Node) (string, int) {
	if node.StartLine < 1 || node.EndLine > len(lines) {
		return node.Next.Value, -1
	}
	text := []byte(strings.Join(lines[node.StartLine-1:node.EndLine], ""))
	i := 0
	blank := func(stop func(byte) bool) {
		for i < len(text) && !stop(text[i]) {
			if text[i] != '\n' {
				text[i] = ' '
			}
			i++
		}
	}
	space := func(c byte) bool { return c != ' ' && c != '\t' && c != '\\' && c != '\n' && c != '\r' }
	blank(space)
	blank(func(c byte) bool { return c == ' ' || c == '\t' || c == '\n' })
	for {
		blank(space)
		if i+1 < len(text) && text[i] == '-' && text[i+1] == '-' {
			blank(func(c byte) bool { return c == ' ' || c == '\t' || c == '\n' })
			continue
		}
		break
	}
	out := strings.Split(string(text), "\n")
	for n := 1; n < len(out); n++ {
		if trimmed := strings.TrimSpace(out[n]); strings.HasPrefix(trimmed, "#") && strings.HasSuffix(strings.TrimRight(out[n-1], " \t\r"), "\\") {
			out[n] = strings.Repeat(" ", len(out[n])) + "\\"
		}
	}
	return strings.Join(out, "\n"), 0
}

func reachImagePath(root, context string, chain []*reachStage, dir string) (string, bool) {
	best, bestDest := "", ""
	for _, stage := range chain {
		for _, copy := range stage.copies {
			for _, source := range copy.sources {
				sourceDir := source
				if strings.ContainsAny(path.Base(source), "*?[") {
					sourceDir = path.Dir(source)
				} else if info, err := os.Stat(filepath.Join(root, filepath.FromSlash(path.Join(context, source)))); err != nil || !info.IsDir() {
					continue
				}
				dest := path.Clean(copy.dest)
				if dest != dir && !strings.HasPrefix(dir, dest+"/") && dest != "/" {
					continue
				}
				if len(dest) > len(bestDest) || best == "" {
					rest := strings.TrimPrefix(strings.TrimPrefix(dir, dest), "/")
					best, bestDest = path.Join(context, sourceDir, rest), dest
				}
			}
		}
	}
	return best, best != ""
}

func reachShellScript(data []byte) bool {
	first, _, _ := bytes.Cut(data, []byte("\n"))
	if !bytes.HasPrefix(first, []byte("#!")) {
		return false
	}
	fields := strings.Fields(string(first[2:]))
	for _, field := range fields {
		switch path.Base(field) {
		case "sh", "bash", "dash", "ash":
			return true
		}
	}
	return false
}
