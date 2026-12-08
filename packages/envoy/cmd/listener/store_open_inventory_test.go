package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// storeOpenFuncs is each function that opens a store whose cache watchers run until its StopWatch,
// by the import path of its package.
var storeOpenFuncs = map[string][]string{
	envoyModule + "/internal/store":   {"Open"},
	envoyModule + "/internal/cistore": {"Open"},
	envoyModule + "/internal/session": {"OpenSessionRegistry", "OpenKnownSessions"},
}

// unstoppedStoreOpensIn reads the Go file at path and answers each open of a store
// (storeOpenFuncs) in it that leaves the store's watchers running, as "<file>:<line>: <why>", and
// the name of the function each open of the file is in. An open stops them when its function
// registers the stop of the variable it keeps the store in, after the open: t.Cleanup(<v>.StopWatch)
// (on any receiver, a *testing.B's among them), defer <v>.StopWatch(), or a cleanup or deferred
// func literal that calls <v>.StopWatch(). The registration is read in the function the open is
// in and in each function around it, never in another closure, whose <v> is another variable. An
// open in a helper named in checked (the helpers TestTheRigsStopTheWatchersOfTheStoresTheyOpen
// runs) leaves nothing running when the helper hands the store back (handsBack), since that test
// reads every store the helper hands back.
func unstoppedStoreOpensIn(t *testing.T, path string, checked map[string]bool) (unstopped, openers []string) {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	opens := map[string]map[string]bool{}
	for _, spec := range file.Imports {
		imported, _ := strconv.Unquote(spec.Path.Value)
		funcs, ok := storeOpenFuncs[imported]
		if !ok {
			continue
		}
		name := imported[strings.LastIndex(imported, "/")+1:]
		if spec.Name != nil {
			name = spec.Name.Name
		}
		opens[name] = map[string]bool{}
		for _, fn := range funcs {
			opens[name][fn] = true
		}
	}
	if len(opens) == 0 {
		return nil, nil
	}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		var stack []ast.Node
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			if node == nil {
				stack = stack[:len(stack)-1]
				return true
			}
			stack = append(stack, node)
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			selector, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			pkg, ok := selector.X.(*ast.Ident)
			if !ok || !opens[pkg.Name][selector.Sel.Name] {
				return true
			}
			openers = append(openers, fn.Name.Name)
			if why := leftRunning(fn, stack, call, checked); why != "" {
				at := fset.Position(call.Pos())
				unstopped = append(unstopped, fmt.Sprintf("%s:%d: %s.%s in %s %s", filepath.Base(at.Filename), at.Line, pkg.Name, selector.Sel.Name, fn.Name.Name, why))
			}
			return true
		})
	}
	return unstopped, openers
}

// leftRunning says why the open call, in fn at the end of stack (the nodes from fn's body down to
// call), leaves its store's watchers running, or answers "" when it does not.
func leftRunning(fn *ast.FuncDecl, stack []ast.Node, call *ast.CallExpr, checked map[string]bool) string {
	var kept ast.Expr
	switch parent := stack[len(stack)-2].(type) {
	case *ast.AssignStmt:
		kept = assignedTo(parent.Lhs, parent.Rhs, call)
	case *ast.ValueSpec:
		names := make([]ast.Expr, len(parent.Names))
		for i, name := range parent.Names {
			names[i] = name
		}
		kept = assignedTo(names, parent.Values, call)
	case *ast.ReturnStmt:
		inClosure := slices.ContainsFunc(stack, func(node ast.Node) bool { _, closure := node.(*ast.FuncLit); return closure })
		if checked[fn.Name.Name] && !inClosure {
			return ""
		}
		return "returns its store, from no helper TestTheRigsStopTheWatchersOfTheStoresTheyOpen runs, and nothing stops its watchers"
	}
	if blank, _ := kept.(*ast.Ident); kept == nil || blank != nil && blank.Name == "_" {
		return "keeps its store in no variable, so nothing stops its watchers"
	}
	v := types.ExprString(kept)
	if stopsWatchers(fn.Body, call, v) || checked[fn.Name.Name] && handsBack(fn, kept) {
		return ""
	}
	return fmt.Sprintf("keeps its store in %s and neither registers the stop of its watchers (t.Cleanup(%[1]s.StopWatch), defer %[1]s.StopWatch(), or a cleanup that calls %[1]s.StopWatch()) nor hands it back from a helper TestTheRigsStopTheWatchersOfTheStoresTheyOpen runs", v)
}

// assignedTo is the target of lhs that value, one of rhs, is assigned to: the first of lhs when
// value is rhs's only call (a store and its error), else the one in value's place.
func assignedTo(lhs, rhs []ast.Expr, value ast.Expr) ast.Expr {
	for i, each := range rhs {
		switch {
		case each != value:
		case len(rhs) == 1 && len(lhs) > 0:
			return lhs[0]
		case i < len(lhs):
			return lhs[i]
		}
	}
	return nil
}

// stopsWatchers reports whether body registers the stop of v's watchers after the open call
// (unstoppedStoreOpensIn names each registration it reads), in open's own function or one around
// it.
func stopsWatchers(body *ast.BlockStmt, open *ast.CallExpr, v string) bool {
	stop := v + ".StopWatch"
	found := false
	ast.Inspect(body, func(node ast.Node) bool {
		if found {
			return false
		}
		switch node := node.(type) {
		case *ast.FuncLit:
			// Another closure's v is another variable; a cleanup's own func literal is read at
			// its Cleanup or defer, below.
			return node.Pos() <= open.Pos() && open.End() <= node.End()
		case *ast.DeferStmt:
			if node.Pos() > open.End() {
				deferred, closure := node.Call.Fun.(*ast.FuncLit)
				found = types.ExprString(node.Call.Fun) == stop && len(node.Call.Args) == 0 || closure && callsStop(deferred.Body, stop)
			}
		case *ast.CallExpr:
			selector, ok := node.Fun.(*ast.SelectorExpr)
			if ok && selector.Sel.Name == "Cleanup" && len(node.Args) == 1 && node.Pos() > open.End() {
				cleanup, closure := node.Args[0].(*ast.FuncLit)
				found = types.ExprString(node.Args[0]) == stop || closure && callsStop(cleanup.Body, stop)
			}
		}
		return !found
	})
	return found
}

// callsStop reports whether body calls stop, a "<v>.StopWatch".
func callsStop(body *ast.BlockStmt, stop string) bool {
	found := false
	ast.Inspect(body, func(node ast.Node) bool {
		if call, ok := node.(*ast.CallExpr); ok && len(call.Args) == 0 && types.ExprString(call.Fun) == stop {
			found = true
		}
		return !found
	})
	return found
}

// handsBack reports whether fn returns the store kept in kept, or a value built from it: the
// variable kept is rooted in, and every variable assigned a value that names one of those (a
// composite literal that holds it, a call it is passed to, a closure that returns it), followed
// to the end, and then whether one of fn's own return statements names one of them. A method's
// result on one of them (registry.List()) is not the store.
func handsBack(fn *ast.FuncDecl, kept ast.Expr) bool {
	held := map[string]bool{rootName(kept): true}
	for grown := true; grown; {
		grown = false
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			var lhs, rhs []ast.Expr
			switch node := node.(type) {
			case *ast.AssignStmt:
				lhs, rhs = node.Lhs, node.Rhs
			case *ast.ValueSpec:
				for _, name := range node.Names {
					lhs = append(lhs, name)
				}
				rhs = node.Values
			default:
				return true
			}
			if !slices.ContainsFunc(rhs, func(value ast.Expr) bool { return names(value, held) }) {
				return true
			}
			for _, target := range lhs {
				if name := rootName(target); name != "" && name != "_" && !held[name] {
					held[name] = true
					grown = true
				}
			}
			return true
		})
	}
	return returnsHeld(fn.Type, fn.Body, held)
}

// rootName is the variable expr is rooted in: x for x, x.f, x[i] and *x.
func rootName(expr ast.Expr) string {
	switch expr := expr.(type) {
	case *ast.Ident:
		return expr.Name
	case *ast.SelectorExpr:
		return rootName(expr.X)
	case *ast.IndexExpr:
		return rootName(expr.X)
	case *ast.StarExpr:
		return rootName(expr.X)
	case *ast.ParenExpr:
		return rootName(expr.X)
	}
	return ""
}

// names reports whether node's value can hold one of held (handsBack).
func names(node ast.Node, held map[string]bool) bool {
	found := false
	ast.Inspect(node, func(node ast.Node) bool {
		if found {
			return false
		}
		switch node := node.(type) {
		case *ast.Ident:
			found = held[node.Name]
		case *ast.SelectorExpr:
			// x.f holds what x does; f is a field's name.
			found = names(node.X, held)
			return false
		case *ast.KeyValueExpr:
			// A composite literal's key is a field's name.
			found = names(node.Value, held)
			return false
		case *ast.CallExpr:
			// A method's result is not its receiver; a call's arguments may be in its result.
			if _, method := node.Fun.(*ast.SelectorExpr); !method {
				found = names(node.Fun, held)
			}
			found = found || slices.ContainsFunc(node.Args, func(arg ast.Expr) bool { return names(arg, held) })
			return false
		case *ast.FuncLit:
			// A closure hands on what it returns.
			found = returnsHeld(node.Type, node.Body, held)
			return false
		}
		return true
	})
	return found
}

// returnsHeld reports whether one of body's own return statements, not a closure's, returns one
// of held: names it, or, bare, has a named result of fn that is one of them.
func returnsHeld(fn *ast.FuncType, body *ast.BlockStmt, held map[string]bool) bool {
	found := false
	ast.Inspect(body, func(node ast.Node) bool {
		if found {
			return false
		}
		switch node := node.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			found = slices.ContainsFunc(node.Results, func(result ast.Expr) bool { return names(result, held) })
			if len(node.Results) == 0 && fn.Results != nil {
				for _, field := range fn.Results.List {
					found = found || slices.ContainsFunc(field.Names, func(name *ast.Ident) bool { return held[name.Name] })
				}
			}
		}
		return !found
	})
	return found
}

// Every store a test of this package opens (store.Open, cistore.Open, session.OpenSessionRegistry,
// session.OpenKnownSessions) stops its cache watchers when the test ends: its function registers
// the stop, or it is a helper TestTheRigsStopTheWatchersOfTheStoresTheyOpen runs that hands the
// store back, which that test then checks is stopped. A watcher left running outlives its test
// (TestTheRigsStopTheWatchersOfTheStoresTheyOpen says what it costs). The helpers are those its
// table names (storeOpeningRigs), so the two tests read one list, and a helper the table names
// must open a store.
func TestEveryStoreAListenerTestOpensStopsItsWatchers(t *testing.T) {
	t.Parallel()
	t.Run("the match", func(t *testing.T) {
		const imports = "package a\n\nimport (\n\t\"testing\"\n\n\t\"github.com/sjawhar/envoy/internal/cistore\"\n\t\"github.com/sjawhar/envoy/internal/session\"\n\t\"github.com/sjawhar/envoy/internal/store\"\n)\n\n"
		dir := t.TempDir()
		for _, fixture := range []struct {
			what   string
			source string
			want   int
		}{
			{"t.Cleanup of the method value", imports + "func TestA(t *testing.T) {\n\tr, _ := store.Open(t.Context(), nil)\n\tt.Cleanup(r.StopWatch)\n}\n", 0},
			{"a defer", imports + "func TestA(t *testing.T) {\n\tr, _ := session.OpenSessionRegistry(t.Context(), nil)\n\tdefer r.StopWatch()\n}\n", 0},
			{"a cleanup func literal", imports + "func TestA(t *testing.T) {\n\tr, _ := session.OpenKnownSessions(t.Context(), nil)\n\tt.Cleanup(func() {\n\t\tr.StopWatch()\n\t})\n}\n", 0},
			{"a benchmark's cleanup", imports + "func benchmarkA(b *testing.B) {\n\tr, _ := store.Open(b.Context(), nil)\n\tb.Cleanup(r.StopWatch)\n}\n", 0},
			{"a stop in the outer function", imports + "func TestA(t *testing.T) {\n\tvar r *store.Registry\n\tt.Run(\"a\", func(t *testing.T) { r, _ = store.Open(t.Context(), nil) })\n\tt.Cleanup(r.StopWatch)\n}\n", 0},
			{"no stop", imports + "func TestA(t *testing.T) {\n\tc, _ := cistore.Open(t.Context(), nil, nil)\n\t_ = c\n}\n", 1},
			{"a stop called, not registered", imports + "func TestA(t *testing.T) {\n\tr, _ := store.Open(t.Context(), nil)\n\tr.StopWatch()\n}\n", 1},
			{"a stop registered before the open", imports + "func TestA(t *testing.T) {\n\tvar r *store.Registry\n\tt.Cleanup(r.StopWatch)\n\tr, _ = store.Open(t.Context(), nil)\n}\n", 1},
			{"another store's stop", imports + "func TestA(t *testing.T) {\n\tr, _ := store.Open(t.Context(), nil)\n\to, _ := store.Open(t.Context(), nil)\n\tt.Cleanup(o.StopWatch)\n\t_ = r\n}\n", 1},
			{"a sibling closure's stop", imports + "func TestA(t *testing.T) {\n\tt.Run(\"a\", func(t *testing.T) { r, _ := store.Open(t.Context(), nil); _ = r })\n\tt.Run(\"b\", func(t *testing.T) { r, _ := store.Open(t.Context(), nil); t.Cleanup(r.StopWatch) })\n}\n", 1},
			{"a store kept in no variable", imports + "func TestA(t *testing.T) {\n\t_, _ = store.Open(t.Context(), nil)\n}\n", 1},
			{"a checked helper that hands the store back in a struct", imports + "func checkedHelper(t *testing.T) *rig {\n\tr, _ := store.Open(t.Context(), nil)\n\td := &deps{registry: r}\n\treturn &rig{deps: d}\n}\n", 0},
			{"a checked helper that hands it back through a closure it calls", imports + "func checkedHelper(t *testing.T) (a, b *deps) {\n\topen := func() *deps {\n\t\tr, _ := store.Open(t.Context(), nil)\n\t\treturn &deps{registry: r}\n\t}\n\ta, b = open(), open()\n\treturn\n}\n", 0},
			{"a helper the rigs test does not run", imports + "func uncheckedHelper(t *testing.T) *store.Registry {\n\tr, _ := store.Open(t.Context(), nil)\n\treturn r\n}\n", 1},
			{"a checked helper that hands back only what the store read", imports + "func checkedHelper(t *testing.T) int {\n\tr, _ := store.Open(t.Context(), nil)\n\trows, _ := r.List()\n\treturn len(rows)\n}\n", 1},
			{"a checked helper that keeps the store in a closure it hands back", imports + "func checkedHelper(t *testing.T) func() int {\n\tr, _ := store.Open(t.Context(), nil)\n\treturn func() int { return r.Count() }\n}\n", 1},
			{"the store package under another name", "package a\n\nimport (\n\t\"testing\"\n\n\tst \"github.com/sjawhar/envoy/internal/store\"\n)\n\nfunc TestA(t *testing.T) {\n\tr, _ := st.Open(t.Context(), nil)\n\t_ = r\n}\n", 1},
			{"another package's Open", "package a\n\nimport (\n\t\"testing\"\n\n\t\"example.com/store\"\n)\n\nfunc TestA(t *testing.T) {\n\tr, _ := store.Open(t.Context(), nil)\n\t_ = r\n}\n", 0},
		} {
			path := filepath.Join(dir, "a_test.go")
			if err := os.WriteFile(path, []byte(fixture.source), 0o600); err != nil {
				t.Fatal(err)
			}
			if got, _ := unstoppedStoreOpensIn(t, path, map[string]bool{"checkedHelper": true}); len(got) != fixture.want {
				t.Errorf("%s: found %d opens that leave their watchers running (%q), want %d", fixture.what, len(got), got, fixture.want)
			}
		}
	})
	t.Run("the listener's tests", func(t *testing.T) {
		checked := map[string]bool{}
		for _, rig := range storeOpeningRigs {
			for _, helper := range rig.helpers {
				checked[helper] = true
			}
		}
		paths, err := filepath.Glob("*_test.go")
		if err != nil {
			t.Fatal(err)
		}
		opened := map[string]bool{}
		opens := 0
		for _, path := range paths {
			unstopped, openers := unstoppedStoreOpensIn(t, path, checked)
			opens += len(openers)
			for _, opener := range openers {
				opened[opener] = true
			}
			for _, open := range unstopped {
				t.Error(open)
			}
		}
		// A walk that found no open looked at nothing.
		if opens == 0 {
			t.Fatalf("no _test.go file of this package opens a store, out of %d read", len(paths))
		}
		for _, helper := range slices.Sorted(maps.Keys(checked)) {
			if !opened[helper] {
				t.Errorf("TestTheRigsStopTheWatchersOfTheStoresTheyOpen runs %s for the stores it opens, and no function of that name in this package's tests opens one", helper)
			}
		}
	})
}
