package main

import (
	"cmp"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
)

func reachStartCommands(entries []entryRoot) map[string]string {
	commands := map[string]string{}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name, "legion ") || entry.Name == "legion" {
			commands[entry.Name] = entry.Name
		} else {
			commands[filepath.Base(entry.Name)] = entry.Name
		}
	}
	return commands
}

func reachStartTarget(commands map[string]string, words []string) string {
	if len(words) == 0 {
		return ""
	}
	words = append([]string{filepath.Base(words[0])}, words[1:]...)
	for n := len(words); n > 0; n-- {
		entry := commands[strings.Join(words[:n], " ")]
		if entry != "" {
			if n > 1 || words[0] != "legion" || len(words) == 1 || strings.HasPrefix(words[1], "-") {
				return entry
			}
			return ""
		}
	}
	return ""
}

func findEntryStarts(rows []row, entries []entryRoot, worlds []*world) map[string][]entryStart {
	starts := map[string][]entryStart{}
	commands := reachStartCommands(entries)
	add := func(words []string, start entryStart) {
		if entry := reachStartTarget(commands, words); entry != "" {
			starts[entry] = append(starts[entry], start)
		}
	}
	hasProcessRows := false
	for i, r := range rows {
		for _, via := range r.Via {
			if via.Medium != "process" || via.Role != "start" {
				continue
			}
			hasProcessRows = true
			for _, end := range r.From {
				if end.File != "" && end.Line > 0 {
					start := entryStart{Row: &i, File: end.File, Line: end.Line}
					for _, command := range []string{via.Name, via.Store + " " + via.Name, r.Name} {
						add(strings.Fields(command), start)
					}
				}
			}
		}
	}
	if !hasProcessRows {
		for _, w := range worlds {
			w.constantStarts(func(words []string, start entryStart, _ *ssa.Function, _ []reachStep) {
				if strings.HasPrefix(start.File, "packages/daemon/") {
					add(words, start)
				}
			})
		}
	}
	for entry, sites := range starts {
		slices.SortFunc(sites, func(a, b entryStart) int {
			return cmp.Or(cmp.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line), cmp.Compare(startIndex(a), startIndex(b)))
		})
		starts[entry] = slices.CompactFunc(sites, func(a, b entryStart) bool {
			return a.File == b.File && a.Line == b.Line && startIndex(a) == startIndex(b)
		})
	}
	return starts
}

func startIndex(site entryStart) int {
	if site.Row == nil {
		return -1
	}
	return *site.Row
}

type reachStep struct {
	fn       *ssa.Function
	from, to token.Pos
}

func (w *world) constantStarts(add func([]string, entryStart, *ssa.Function, []reachStep)) {
	functions := map[*ssa.Function]bool{}
	for _, fn := range w.functions {
		functions[fn] = true
	}
	for fn := range w.graph.Nodes {
		if fn != nil {
			functions[fn] = true
		}
	}
	for fn := range functions {
		body := startBody(fn)
		if body == nil {
			continue
		}
		file := w.files[w.fset.File(body.Pos())]
		if file.info == nil {
			continue
		}
		at := func(pos token.Pos) entryStart {
			return entryStart{File: file.name, Line: w.fset.PositionFor(pos, false).Line}
		}
		values := startBindings(file.info, body)
		word := func(expr ast.Expr) string { return startWord(file.info, expr, values) }
		words := func(expressions []ast.Expr) []string { return constantWords(file.info, expressions, values) }
		own := func(n ast.Node) []reachStep { return []reachStep{{fn, n.Pos(), n.End()}} }
		ast.Inspect(body, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.FuncLit:
				return false
			case *ast.CallExpr:
				if program, args, ok := spawnArgs(file.info, n); ok {
					prefix := []string{word(program)}
					if n.Ellipsis.IsValid() && len(args) == 1 && filepath.Base(prefix[0]) == "legion" {
						if argv := commandSlice(file.info, args[0], values); argv != nil {
							resolved := words(argv.Elts)
							if len(argv.Elts) == 0 || len(resolved) > 0 {
								add(append(prefix, resolved...), at(n.Pos()), fn, own(n))
							}
						} else {
							for _, forwarded := range w.forwardedStartWords(fn, file.info, args[0]) {
								add(append(prefix, forwarded.words...), at(n.Pos()), forwarded.caller,
									[]reachStep{{forwarded.caller, forwarded.site, forwarded.site + 1}, own(n)[0]})
							}
						}
					} else {
						prefixWords := words(args)
						if filepath.Base(prefix[0]) != "legion" || len(args) == 0 || len(prefixWords) > 0 {
							add(append(prefix, prefixWords...), at(n.Pos()), fn, own(n))
						}
					}
				}
			case *ast.CompositeLit:
				if named, ok := file.info.TypeOf(n).(*types.Named); ok && named.Obj().Pkg() != nil {
					pkg, name := named.Obj().Pkg().Path(), named.Obj().Name()
					if pkg == "k8s.io/api/core/v1" && name == "Container" || strings.HasSuffix(pkg, "/shimwire") && name == "LauncherStart" {
						for _, element := range n.Elts {
							kv, ok := element.(*ast.KeyValueExpr)
							if ok && (kv.Key.(*ast.Ident).Name == "Command" || kv.Key.(*ast.Ident).Name == "Argv") {
								if argv := commandSlice(file.info, kv.Value, values); argv != nil {
									add(words(argv.Elts), at(n.Pos()), fn, own(n))
								}
							}
						}
					}
				}
				if typ := file.info.TypeOf(n); typ != nil && stringSliceType(typ) && len(n.Elts) > 1 {
					if word(n.Elts[0]) == "legion" && (startToolField(n.Elts[0]) || startsSelf(file.info, n.Elts[0], values)) {
						add(words(n.Elts), at(n.Pos()), fn, own(n))
					}
					if len(n.Elts) > 4 && word(n.Elts[0]) == "/bin/sh" && word(n.Elts[1]) == "-c" {
						script := word(n.Elts[2])
						for i, expr := range n.Elts[4:] {
							if word(expr) == "legion" && strings.Contains(script, `exec "$@"`) {
								add(words(n.Elts[4+i:]), at(n.Pos()), fn, own(n))
								break
							}
						}
					}
				}
			case *ast.BinaryExpr:
				if n.Op == token.ADD {
					left, ok := n.X.(*ast.BinaryExpr)
					if ok && left.Op == token.ADD {
						if quote, ok := left.Y.(*ast.CallExpr); ok && len(quote.Args) == 1 && word(quote.Args[0]) == "legion" {
							callee := sourceCallee(file.info, quote)
							tail := word(n.Y)
							if strings.HasSuffix(packagePath(callee), "/shellprefix") && callee.Name() == "Word" && strings.HasPrefix(tail, " ") {
								argv := append([]string{"legion"}, strings.Fields(tail)...)
								add(argv, at(n.Y.Pos()), fn, own(n))
								if containsShellExec(file.info, left.X) {
									if target := w.graph.Nodes[fn]; target != nil {
										for _, edge := range target.In {
											pos := edge.Site.Common().Pos()
											caller := w.files[w.fset.File(pos)].name
											if strings.HasPrefix(caller, "packages/daemon/") {
												add(argv, entryStart{File: caller, Line: w.fset.PositionFor(pos, false).Line}, edge.Caller.Func,
													[]reachStep{{edge.Caller.Func, pos, pos + 1}, own(n)[0]})
											}
										}
									}
								}
							}
						}
					}
				}
			}
			return true
		})
	}
}

func startBody(fn *ssa.Function) *ast.BlockStmt {
	switch decl := fn.Syntax().(type) {
	case *ast.FuncDecl:
		return decl.Body
	case *ast.FuncLit:
		return decl.Body
	}
	return nil
}

func startBindings(info *types.Info, body *ast.BlockStmt) map[types.Object]ast.Expr {
	values := map[types.Object]ast.Expr{}
	ast.Inspect(body, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.FuncLit:
			return false
		case *ast.AssignStmt:
			for i, left := range n.Lhs {
				if id, ok := left.(*ast.Ident); ok && i < len(n.Rhs) && info.Defs[id] != nil {
					values[info.Defs[id]] = n.Rhs[i]
				}
			}
		case *ast.ValueSpec:
			for i := range min(len(n.Names), len(n.Values)) {
				values[info.Defs[n.Names[i]]] = n.Values[i]
			}
		}
		return true
	})
	return values
}

func constantWords(info *types.Info, expressions []ast.Expr, values map[types.Object]ast.Expr) []string {
	var out []string
	for _, expression := range expressions {
		word := startWord(info, expression, values)
		if word == "" || strings.ContainsAny(word, " \t\n") {
			break
		}
		out = append(out, word)
	}
	return out
}

type reachForwarded struct {
	words  []string
	caller *ssa.Function
	site   token.Pos
}

func (w *world) forwardedStartWords(fn *ssa.Function, info *types.Info, argv ast.Expr) []reachForwarded {
	id, ok := argv.(*ast.Ident)
	if !ok || fn.Signature.Recv() != nil || w.graph.Nodes[fn] == nil {
		return nil
	}
	params := fn.Signature.Params()
	index := -1
	for i := range params.Len() {
		if params.At(i) == info.Uses[id] {
			index = i
			break
		}
	}
	if index < 0 {
		return nil
	}
	var resolved []reachForwarded
	for _, edge := range w.graph.Nodes[fn].In {
		pos := edge.Site.Common().Pos()
		call, ok := w.nodes[pos].(*ast.CallExpr)
		file := w.files[w.fset.File(pos)]
		body := startBody(edge.Caller.Func)
		if !ok || index >= len(call.Args) || file.info == nil || body == nil {
			continue
		}
		values := startBindings(file.info, body)
		if literal := commandSlice(file.info, call.Args[index], values); literal != nil {
			if words := constantWords(file.info, literal.Elts, values); len(words) > 0 {
				resolved = append(resolved, reachForwarded{words, edge.Caller.Func, pos})
			}
		}
	}
	return resolved
}

func stringSliceType(typ types.Type) bool {
	slice, ok := typ.Underlying().(*types.Slice)
	return ok && types.Identical(slice.Elem(), types.Typ[types.String])
}

func containsShellExec(info *types.Info, expression ast.Expr) bool {
	found := false
	ast.Inspect(expression, func(node ast.Node) bool {
		if expr, ok := node.(ast.Expr); ok {
			if c := info.Types[expr].Value; c != nil && c.Kind() == constant.String && constant.StringVal(c) == "exec " {
				found = true
			}
		}
		return !found
	})
	return found
}

func sourceCallee(info *types.Info, call *ast.CallExpr) *types.Func {
	fun := ast.Unparen(call.Fun)
	switch node := fun.(type) {
	case *ast.IndexExpr:
		fun = node.X
	case *ast.IndexListExpr:
		fun = node.X
	}
	switch fun := fun.(type) {
	case *ast.Ident:
		fn, _ := info.Uses[fun].(*types.Func)
		return fn
	case *ast.SelectorExpr:
		fn, _ := info.Uses[fun.Sel].(*types.Func)
		return fn
	}
	return nil
}

func spawnArgs(info *types.Info, call *ast.CallExpr) (ast.Expr, []ast.Expr, bool) {
	fn := sourceCallee(info, call)
	pkg := packagePath(fn)
	if fn == nil {
		return nil, nil, false
	}
	var skip int
	switch {
	case pkg == "os/exec" && fn.Name() == "Command":
	case pkg == "os/exec" && fn.Name() == "CommandContext":
		skip = 1
	case pkg == "syscall" && fn.Name() == "Exec":
		if len(call.Args) == 3 {
			return call.Args[0], call.Args[1:2], true
		}
		return nil, nil, false
	case pkg == "github.com/sjawhar/legion/daemon/internal/clikit" && (fn.Name() == "ExecSibling" || fn.Name() == "Exec"):
	default:
		return nil, nil, false
	}
	if len(call.Args) <= skip {
		return nil, nil, false
	}
	return call.Args[skip], call.Args[skip+1:], true
}

func commandSlice(info *types.Info, expression ast.Expr, values map[types.Object]ast.Expr) *ast.CompositeLit {
	for expression != nil {
		switch expr := ast.Unparen(expression).(type) {
		case *ast.CompositeLit:
			return expr
		case *ast.Ident:
			expression = values[info.Uses[expr]]
		case *ast.CallExpr:
			fn := sourceCallee(info, expr)
			builtin, _ := expr.Fun.(*ast.Ident)
			if len(expr.Args) > 0 && (packagePath(fn) == "slices" && fn.Name() == "Concat" || builtin != nil && builtin.Name == "append") {
				expression = expr.Args[0]
				continue
			}
			return nil
		default:
			return nil
		}
	}
	return nil
}

func startToolField(expression ast.Expr) bool {
	sel, ok := expression.(*ast.SelectorExpr)
	return ok && strings.EqualFold(sel.Sel.Name, "legion")
}

func startsSelf(info *types.Info, expression ast.Expr, values map[types.Object]ast.Expr) bool {
	if id, ok := expression.(*ast.Ident); ok {
		expression = values[info.Uses[id]]
	}
	call, ok := expression.(*ast.CallExpr)
	if !ok {
		return false
	}
	fn := sourceCallee(info, call)
	return packagePath(fn) == "os" && fn.Name() == "Executable"
}

func startWord(info *types.Info, expression ast.Expr, values map[types.Object]ast.Expr) string {
	for expression != nil {
		expression = ast.Unparen(expression)
		if c := info.Types[expression].Value; c != nil && c.Kind() == constant.String {
			return constant.StringVal(c)
		}
		if startToolField(expression) {
			return "legion"
		}
		if call, ok := expression.(*ast.CallExpr); ok {
			fn := sourceCallee(info, call)
			if packagePath(fn) == "github.com/sjawhar/legion/daemon/internal/clikit" && fn.Name() == "Sibling" && len(call.Args) == 1 {
				expression = call.Args[0]
				continue
			}
			if startsSelf(info, call, values) {
				return "legion"
			}
		}
		if id, ok := expression.(*ast.Ident); ok {
			if rhs := values[info.Uses[id]]; rhs != nil {
				expression = rhs
				continue
			}
			if id.Name == "legion" {
				return "legion"
			}
		}
		return ""
	}
	return ""
}
