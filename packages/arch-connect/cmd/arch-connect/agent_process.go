package main

import (
	"fmt"
	"go/types"
	"path"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/ssa"
	"mvdan.cc/sh/v3/syntax"
)

const (
	liftDepth   = 8
	liftReads   = 48
	liftCallers = 40
	nameWords   = 3
)

type started struct {
	program phrase
	words   []string
	store   string
	how     []string
	open    string
	child   words
	args    words
}

type startCall struct {
	api     string
	program int
	argv    int
	argv0   bool
}

func startAPI(f *types.Func) (startCall, bool) {
	if f == nil {
		return startCall{}, false
	}
	switch packagePath(f) + "." + f.Name() {
	case "os/exec.Command":
		return startCall{"exec.Command", 0, 1, false}, true
	case "os/exec.CommandContext":
		return startCall{"exec.CommandContext", 1, 2, false}, true
	case "os.StartProcess":
		return startCall{"os.StartProcess", 0, 1, true}, true
	case "syscall.Exec", "syscall.ForkExec", "syscall.StartProcess", "golang.org/x/sys/unix.Exec":
		return startCall{packagePath(f)[strings.LastIndex(packagePath(f), "/")+1:] + "." + f.Name(), 0, 1, true}, true
	}
	return startCall{}, false
}

type lift[T any] struct {
	chain  []ssa.CallInstruction
	found  []T
	notes  []string
	elided int
}

type reading = lift[started]

func liftRead[T any](w *world, fn *ssa.Function, read func(r *reader, e *env) ([]T, []*hole)) []lift[T] {
	ix := w.agentIndex()
	var out []lift[T]
	var visit func(chain []ssa.CallInstruction)
	visit = func(chain []ssa.CallInstruction) {
		root := fn
		if len(chain) > 0 {
			root = chain[len(chain)-1].Parent()
		}
		r := w.reader(root)
		found, consumed := read(r, chainEnv(fn, chain))
		var params []*ssa.Parameter
		for _, h := range consumed {
			if h != nil && h.param != nil && h.param.Parent() == root {
				params = append(params, h.param)
			}
		}
		sites := ix.callers(root)
		if len(params) == 0 || len(chain) >= liftDepth || len(out) >= liftReads || len(sites) == 0 || len(sites) > liftCallers {
			out = append(out, lift[T]{chain: chain, found: found, notes: r.noteList(), elided: r.elided})
			return
		}
		visited := false
		for _, site := range sites {
			if slices.Contains(chain, site) {
				continue
			}
			visited = true
			visit(append(slices.Clone(chain), site))
		}
		if !visited {
			out = append(out, lift[T]{chain: chain, found: found, notes: r.noteList(), elided: r.elided})
		}
	}
	visit(nil)
	return out
}

func (w *world) lifted(fn *ssa.Function, read func(r *reader, e *env) ([]started, []*hole)) []reading {
	return liftRead(w, fn, read)
}

func chainEnv(fn *ssa.Function, chain []ssa.CallInstruction) *env {
	var e *env
	for k := len(chain) - 1; k >= 0; k-- {
		callee := fn
		if k > 0 {
			callee = chain[k-1].Parent()
		}
		args := chain[k].Common().Args
		next := &env{bind: map[ssa.Value]vb{}}
		if len(callee.Params) == len(args) {
			for i, p := range callee.Params {
				next.bind[p] = vb{args[i], e}
			}
		}
		e = next
	}
	return e
}

func chainWords(chain []ssa.CallInstruction) string {
	if len(chain) == 0 {
		return ""
	}
	var steps []string
	for _, c := range chain {
		steps = append(steps, shortFunc(c.Parent()))
	}
	return "; parameters bound at the calls in " + strings.Join(steps, " <- ")
}

func interpret(argv words, store string, how []string, depth int) (out []started, consumed []*hole) {
	if len(argv) == 0 || depth > 6 {
		return nil, nil
	}
	if argv[0].spread != nil {
		return []started{{program: phrase{{hole: argv[0].spread}}, store: store, how: how}}, []*hole{argv[0].spread}
	}
	program := argv[0].word
	consumed = append(consumed, program.holes()...)
	name, _ := programName(program)
	rest := argv[1:]
	switch name {
	case "sh", "bash", "dash":
		if len(rest) >= 2 && rest[0].spread == nil && rest[1].spread == nil {
			if flag, ok := rest[0].word.constant(); ok && strings.HasPrefix(flag, "-") && strings.HasSuffix(flag, "c") {
				found, more := parseShell(rest[1].word, rest[2:], store, append(slices.Clone(how), name+" "+flag+" runs a shell string"), depth+1)
				return found, append(consumed, more...)
			}
		}
	case "tmux":
		return interpretTmux(program, rest, store, how, depth)
	case "sudo":
		inner, more, ok := skipOptions(rest, []string{"-u", "-g", "-C", "-D", "-h", "-p", "-U", "-r", "-t", "-T", "-R"})
		consumed = append(consumed, more...)
		if ok {
			found, more := interpret(inner, store, append(slices.Clone(how), "sudo runs the words after its options"), depth+1)
			return found, append(consumed, more...)
		}
	case "env":
		inner := rest
		for len(inner) > 0 && inner[0].spread == nil {
			w, ok := inner[0].word.constant()
			if !ok || !(strings.HasPrefix(w, "-") || strings.Contains(w, "=")) {
				break
			}
			if w == "-u" && len(inner) > 1 {
				inner = inner[1:]
			}
			inner = inner[1:]
		}
		found, more := interpret(inner, store, append(slices.Clone(how), "env runs the words after its settings"), depth+1)
		return found, append(consumed, more...)
	case "exec", "nohup", "setsid":
		found, more := interpret(rest, store, how, depth+1)
		return found, append(consumed, more...)
	}
	s := started{program: program, store: store, how: how, args: rest}
	for i, e := range rest {
		if e.spread != nil {
			break
		}
		if w, ok := e.word.constant(); ok && w == "--" {
			s.child = rest[i+1:]
			break
		}
	}
	for _, e := range rest {
		if len(s.words) == nameWords {
			break
		}
		if e.spread != nil {
			consumed = append(consumed, e.spread)
			break
		}
		w, ok := e.word.constant()
		if !ok {
			consumed = append(consumed, e.word.holes()...)
			break
		}
		if w == "" || strings.HasPrefix(w, "-") || strings.ContainsAny(w, "=/ \t\n$'\"") {
			break
		}
		s.words = append(s.words, w)
	}
	return []started{s}, consumed
}

func skipOptions(ws words, valued []string) (words, []*hole, bool) {
	for len(ws) > 0 {
		if ws[0].spread != nil {
			return nil, []*hole{ws[0].spread}, false
		}
		w, ok := ws[0].word.constant()
		if !ok {
			return ws, nil, true
		}
		switch {
		case w == "--":
			return ws[1:], nil, true
		case slices.Contains(valued, w):
			if len(ws) < 2 {
				return nil, nil, false
			}
			ws = ws[2:]
		case strings.HasPrefix(w, "-"):
			ws = ws[1:]
		default:
			return ws, nil, true
		}
	}
	return nil, nil, false
}

func skipPaneOptions(ws words, valued []string) (command words, assumed []string, consumed []*hole, ok bool) {
	for len(ws) > 0 {
		if ws[0].spread != nil {
			if len(ws) == 1 {
				return nil, assumed, []*hole{ws[0].spread}, false
			}
			assumed = append(assumed, ws[0].spread.what)
			consumed = append(consumed, ws[0].spread)
			ws = ws[1:]
			continue
		}
		w, isConst := ws[0].word.constant()
		switch {
		case !isConst:
			return ws, assumed, consumed, true
		case w == "--":
			return ws[1:], assumed, consumed, true
		case slices.Contains(valued, w):
			if len(ws) < 2 {
				return nil, assumed, consumed, false
			}
			ws = ws[2:]
		case strings.HasPrefix(w, "-"):
			ws = ws[1:]
		default:
			return ws, assumed, consumed, true
		}
	}
	return nil, assumed, consumed, false
}

var (
	tmuxValued     = []string{"-L", "-S", "-f", "-c", "-T"}
	tmuxPaneVerbs  = map[string][]string{"new-window": {"-c", "-e", "-F", "-n", "-t"}, "neww": {"-c", "-e", "-F", "-n", "-t"}, "split-window": {"-c", "-e", "-F", "-l", "-p", "-t"}, "splitw": {"-c", "-e", "-F", "-l", "-p", "-t"}, "new-session": {"-c", "-e", "-F", "-n", "-s", "-t", "-x", "-y", "-f"}, "respawn-pane": {"-c", "-e", "-t"}, "respawn-window": {"-c", "-e", "-t"}}
	shellBuiltins  = []string{"export", "unset", "set", "cd", "hash", "true", "false", ":", "[", "test", "echo", "printf", "read", "trap", "wait", "shift", "eval", ".", "source", "alias", "ulimit", "umask", "return", "exit", "break", "continue", "local", "readonly", "type"}
	holePlaceholer = "__legion_hole_%d__"
)

func interpretTmux(program phrase, rest words, store string, how []string, depth int) ([]started, []*hole) {
	consumed := program.holes()
	ws, more, ok := skipOptions(rest, tmuxValued)
	consumed = append(consumed, more...)
	tmux := started{program: program, store: store, how: how}
	if !ok || len(ws) == 0 {
		return []started{tmux}, consumed
	}
	verb, isConst := ws[0].word.constant()
	if ws[0].spread != nil || !isConst {
		if ws[0].spread != nil {
			consumed = append(consumed, ws[0].spread)
		} else {
			consumed = append(consumed, ws[0].word.holes()...)
		}
		return []started{tmux}, consumed
	}
	tmux.words = []string{verb}
	out := []started{tmux}
	valued, runs := tmuxPaneVerbs[verb]
	if !runs {
		return out, consumed
	}
	command, assumed, more, ok := skipPaneOptions(ws[1:], valued)
	consumed = append(consumed, more...)
	if !ok || len(command) == 0 {
		return out, consumed
	}
	paneHow := append(slices.Clone(how), "tmux "+verb+" runs the words after its options in a new pane")
	if len(assumed) > 0 {
		paneHow = append(paneHow, "the run-time words before the command ("+strings.Join(assumed, "; ")+") are taken as options, since a constant command word follows them")
	}
	if len(command) == 1 && command[0].spread == nil {
		found, more := parseShell(command[0].word, nil, "tmux pane", paneHow, depth+1)
		return append(out, found...), append(consumed, more...)
	}
	found, more := interpret(command, "tmux pane", paneHow, depth+1)
	return append(out, found...), append(consumed, more...)
}

func parseShell(script phrase, positional words, store string, how []string, depth int) ([]started, []*hole) {
	var text strings.Builder
	var holes []*hole
	for _, p := range script {
		if p.hole != nil {
			fmt.Fprintf(&text, holePlaceholer, len(holes))
			holes = append(holes, p.hole)
			continue
		}
		text.WriteString(p.text)
	}
	file, err := syntax.NewParser().Parse(strings.NewReader(text.String()), "")
	if err != nil {
		return []started{{program: textPhrase("sh"), store: store, how: how, open: "the shell string does not parse: " + err.Error()}}, nil
	}
	functions := map[string]bool{}
	syntax.Walk(file, func(node syntax.Node) bool {
		if fd, ok := node.(*syntax.FuncDecl); ok && fd.Name != nil {
			functions[fd.Name.Value] = true
		}
		return true
	})
	exits := agentShellExits(file)
	alts := []agentShellArgs{{from: 1}}
	if len(positional) == 0 {
		alts = []agentShellArgs{{from: -1}}
	}
	var out []started
	var consumed []*hole
	for _, stmt := range file.Stmts {
		top, _ := stmt.Cmd.(*syntax.CallExpr)
		syntax.Walk(stmt, func(node syntax.Node) bool {
			call, ok := node.(*syntax.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			for _, v := range agentShellVariants(call, call == top, alts, positional, holes, how) {
				found, more := agentShellCommand(v.ws, v.steps, functions, store, depth)
				out = append(out, found...)
				consumed = append(consumed, more...)
			}
			return true
		})
		alts = agentShellStep(stmt, alts, exits)
	}
	return out, consumed
}

func agentShellCommand(ws words, steps []string, functions map[string]bool, store string, depth int) ([]started, []*hole) {
	if len(ws) == 0 {
		return nil, nil
	}
	if ws[0].spread == nil {
		first, _ := ws[0].word.constant()
		switch {
		case slices.Contains(shellBuiltins, first) || functions[first]:
			return nil, nil
		case first == "exec" || first == "command":
			ws = ws[1:]
		}
	}
	return interpret(ws, store, steps, depth+1)
}

func agentShellAllArgs(word *syntax.Word) bool {
	parts := word.Parts
	if len(parts) == 1 {
		if q, ok := parts[0].(*syntax.DblQuoted); ok {
			parts = q.Parts
		}
	}
	if len(parts) != 1 {
		return false
	}
	pe, ok := parts[0].(*syntax.ParamExp)
	return ok && pe.Param != nil && pe.Param.Value == "@" && !pe.Length && !pe.Excl && pe.Index == nil && pe.Slice == nil && pe.Repl == nil && pe.Exp == nil
}

func agentTopShift(call *syntax.CallExpr) (int, bool) {
	if call == nil || len(call.Args) == 0 || len(call.Assigns) > 0 || call.Args[0].Lit() != "shift" || len(call.Args) > 2 {
		return 0, false
	}
	if len(call.Args) == 1 {
		return 1, true
	}
	n, err := strconv.Atoi(call.Args[1].Lit())
	if err != nil || n < 0 {
		return -1, true
	}
	return n, true
}

func agentShellResets(stmt *syntax.Stmt) bool {
	resets := false
	syntax.Walk(stmt, func(node syntax.Node) bool {
		call, ok := node.(*syntax.CallExpr)
		if !ok || len(call.Args) == 0 {
			return true
		}
		switch call.Args[0].Lit() {
		case "shift":
			resets = true
		case "set":
			for _, a := range call.Args[1:] {
				if lit := a.Lit(); lit == "--" || lit == "" || !(strings.HasPrefix(lit, "-") || strings.HasPrefix(lit, "+")) {
					resets = true
				}
			}
		}
		return true
	})
	return resets
}

func shellWord(word *syntax.Word, holes []*hole) phrase {
	p := phrase{}
	var parts func([]syntax.WordPart)
	literal := func(s string) {
		for s != "" {
			i := strings.Index(s, "__legion_hole_")
			if i < 0 {
				p = joinPhrases(p, textPhrase(s))
				return
			}
			p = joinPhrases(p, textPhrase(s[:i]))
			rest := s[i+len("__legion_hole_"):]
			j := strings.Index(rest, "__")
			n, err := strconv.Atoi(rest[:max(j, 0)])
			if j < 0 || err != nil || n >= len(holes) {
				p = joinPhrases(p, textPhrase(s[i:]))
				return
			}
			p = joinPhrases(p, phrase{{hole: holes[n]}})
			s = rest[j+2:]
		}
	}
	parts = func(ps []syntax.WordPart) {
		for _, part := range ps {
			switch part := part.(type) {
			case *syntax.Lit:
				literal(part.Value)
			case *syntax.SglQuoted:
				literal(part.Value)
			case *syntax.DblQuoted:
				parts(part.Parts)
			case *syntax.ParamExp:
				name := ""
				if part.Param != nil {
					name = part.Param.Value
				}
				p = joinPhrases(p, holePhrase("shell variable $%s", name))
			default:
				p = joinPhrases(p, holePhrase("a shell expansion"))
			}
		}
	}
	parts(word.Parts)
	return p
}

func programName(p phrase) (string, bool) {
	if s, ok := p.constant(); ok {
		if s == "/proc/self/exe" {
			return "", true
		}
		return path.Base(s), false
	}
	last := p[len(p)-1]
	if last.hole != nil {
		if last.hole.self {
			return "", true
		}
		return "*", false
	}
	if i := strings.LastIndex(last.text, "/"); i >= 0 && i < len(last.text)-1 {
		return last.text[i+1:], false
	}
	return "*", false
}

func programHole(p phrase) string {
	for _, h := range p.holes() {
		return h.what
	}
	return ""
}
