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

// unstoppedStoreOpensIn inventories recognized package-selector opens in function bodies of
// a Go test source file, including nested functions. It reports "<file>:<line>: <why>" and the enclosing
// function names. It does not discover aliased opener functions or package initializers.
// A stop must be registered after the open's error guard and before later fatal-capable setup:
// a method-value Cleanup or defer, or an unconditional straight-line literal capturing a
// variable declared by the open and never rebound. A checked helper may instead hand its store
// back for the runtime inventory (handsBack). Unsupported stop forms are diagnosed, not assumed safe.
func unstoppedStoreOpensIn(t *testing.T, path string, checked map[string]bool) (unstopped, openers []string) {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, 0)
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
			if !ok || pkg.Obj != nil || !opens[pkg.Name][selector.Sel.Name] {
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
	if stopsWatchers(stack, call, kept) || checked[fn.Name.Name] && handsBack(fn, kept) {
		return ""
	}
	v := types.ExprString(kept)
	return fmt.Sprintf("keeps its store in %[1]s. It neither registers the stop of its watchers in a proven form nor returns a covered store. "+
		"Register t.Cleanup(%[1]s.StopWatch) or defer %[1]s.StopWatch() after the open's error check, before later calls. "+
		"A cleanup literal must stop the open-declared variable unconditionally, without later rebinding. "+
		"Returned stores need a helper checked by TestTheRigsStopTheWatchersOfTheStoresTheyOpen.", v)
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

// stopsWatchers accepts a registration reached in a straight line after the open and its
// error guard, before any later call that could end the test. Only a synchronous Run may put
// the open in a child function and its registration in the parent.
func stopsWatchers(stack []ast.Node, open *ast.CallExpr, kept ast.Expr) bool {
	var openErr ast.Expr
	switch parent := stack[len(stack)-2].(type) {
	case *ast.AssignStmt:
		if len(parent.Lhs) == 2 {
			openErr = parent.Lhs[1]
		}
	case *ast.ValueSpec:
		if len(parent.Names) == 2 {
			openErr = parent.Names[1]
		}
	}
	inOpenBlock := true
	for i := len(stack) - 1; i >= 0; i-- {
		switch node := stack[i].(type) {
		case *ast.FuncLit:
			call, ok := stack[i-1].(*ast.CallExpr)
			if !ok || len(call.Args) != 2 || call.Args[1] != node {
				return false
			}
			method, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || method.Sel.Name != "Run" || callsParallel(node.Body) {
				return false
			}
		case *ast.IfStmt:
			if node.Init == nil || node.Init.End() < open.End() || !openErrorGuard(node, open, openErr) {
				return false
			}
		case *ast.ForStmt, *ast.RangeStmt, *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt:
			return false
		case *ast.BlockStmt:
			for j, stmt := range node.List {
				if stmt.Pos() <= open.Pos() && open.End() <= stmt.End() {
					_, inIf := stmt.(*ast.IfStmt)
					found, blocked := stopRegisteredAfter(node.List[j+1:], stack[0], open, kept, openErr, inOpenBlock && !inIf)
					if found || blocked {
						return found
					}
					break
				}
			}
			inOpenBlock = false
		}
	}
	return false
}

func stopRegisteredAfter(after []ast.Stmt, body ast.Node, open *ast.CallExpr, kept, openErr ast.Expr, allowGuard bool) (found, blocked bool) {
	for idx, stmt := range after {
		var callback ast.Expr
		switch stmt := stmt.(type) {
		case *ast.DeferStmt:
			if len(stmt.Call.Args) == 0 {
				callback = stmt.Call.Fun
			}
		case *ast.ExprStmt:
			if call, ok := stmt.X.(*ast.CallExpr); ok && len(call.Args) == 1 {
				if method, ok := call.Fun.(*ast.SelectorExpr); ok && method.Sel.Name == "Cleanup" {
					callback = call.Args[0]
				}
			}
		}
		if callback != nil {
			if isStoreStop(callback, kept) {
				return true, false // A method value captures its receiver now, not at cleanup time.
			}
			if literal, ok := callback.(*ast.FuncLit); ok && straightLineStop(literal.Body, kept) {
				// The open must declare the variable anew each time it runs (in a loop or
				// repeated closure call). It must still hold the opened store at cleanup,
				// including writes in later or other registered closures.
				return declaredByOpen(kept, open) && !storeRebound(body, kept, open.End()), true
			}
			if storeRebound(stmt, kept, open.End()) || canEndBeforeStop(callback) {
				return false, true
			}
			continue // A function value or literal with no call computing it runs nothing now.
		}
		if idx == 0 && allowGuard {
			if guard, ok := stmt.(*ast.IfStmt); ok && openErrorGuard(guard, open, openErr) {
				continue
			}
		}
		if storeRebound(stmt, kept, open.End()) || canEndBeforeStop(stmt) {
			return false, true
		}
	}
	return false, false
}

// openErrorGuard recognizes only the open's own error check, not a later setup's check.
func openErrorGuard(stmt *ast.IfStmt, open *ast.CallExpr, openErr ast.Expr) bool {
	if openErr == nil || stmt.Else != nil || len(stmt.Body.List) != 1 {
		return false
	}
	if stmt.Init != nil && (stmt.Init.Pos() > open.Pos() || stmt.Init.End() < open.End()) {
		return false
	}
	condition, ok := stmt.Cond.(*ast.BinaryExpr)
	if !ok || condition.Op != token.NEQ || !sameStoreBinding(condition.X, openErr) {
		return false
	}
	nilValue, ok := condition.Y.(*ast.Ident)
	if !ok || nilValue.Name != "nil" {
		return false
	}
	expression, ok := stmt.Body.List[0].(*ast.ExprStmt)
	if !ok {
		return false
	}
	call, ok := expression.X.(*ast.CallExpr)
	if !ok {
		return false
	}
	method, ok := call.Fun.(*ast.SelectorExpr)
	return ok && (method.Sel.Name == "Fatal" || method.Sel.Name == "Fatalf" || method.Sel.Name == "FailNow")
}

func isStoreStop(expr ast.Expr, kept ast.Expr) bool {
	method, ok := expr.(*ast.SelectorExpr)
	return ok && method.Sel.Name == "StopWatch" && sameStoreBinding(method.X, kept)
}

// declaredByOpen requires the open's own statement to declare kept, so a captured cleanup
// cannot read an outer variable that the open reassigns on each loop iteration or closure call.
func declaredByOpen(kept ast.Expr, open *ast.CallExpr) bool {
	ident, ok := kept.(*ast.Ident)
	if !ok || ident.Obj == nil {
		return false
	}
	decl, ok := ident.Obj.Decl.(ast.Node)
	return ok && decl.Pos() <= open.Pos() && open.End() <= decl.End()
}

// sameStoreBinding compares local objects, and field paths rooted in those objects. Spelling
// alone cannot distinguish a captured variable from one shadowed in a child block.
func sameStoreBinding(a, b ast.Expr) bool {
	switch a := a.(type) {
	case *ast.Ident:
		b, ok := b.(*ast.Ident)
		return ok && a.Obj != nil && a.Obj == b.Obj
	case *ast.SelectorExpr:
		b, ok := b.(*ast.SelectorExpr)
		return ok && a.Sel.Name == b.Sel.Name && sameStoreBinding(a.X, b.X)
	case *ast.ParenExpr:
		return sameStoreBinding(a.X, b)
	}
	return false
}

// storeRebound also catches replacement of a selector's root (d = other before d.registry's
// stop). Writes in literals count for captured cleanups; method captures need only earlier writes.
func storeRebound(node ast.Node, kept ast.Expr, after token.Pos) bool {
	found := false
	ast.Inspect(node, func(node ast.Node) bool {
		if found {
			return false
		}
		if node == nil || node.Pos() <= after {
			return true
		}
		var targets []ast.Expr
		switch node := node.(type) {
		case *ast.AssignStmt:
			targets = node.Lhs
		case *ast.RangeStmt:
			if node.Tok == token.ASSIGN {
				targets = []ast.Expr{node.Key, node.Value}
			}
		}
		for _, target := range targets {
			for value := kept; value != nil; {
				if sameStoreBinding(target, value) {
					found = true
					return false
				}
				selector, ok := value.(*ast.SelectorExpr)
				if !ok {
					break
				}
				value = selector.X
			}
		}
		return !found
	})
	return found
}

// straightLineStop proves a direct stop is reached in a cleanup. A nested or conditional stop
// is not proof, nor is a stop after a call or branch that can return or end the test.
func straightLineStop(body *ast.BlockStmt, kept ast.Expr) bool {
	for _, stmt := range body.List {
		if expression, ok := stmt.(*ast.ExprStmt); ok {
			if call, ok := expression.X.(*ast.CallExpr); ok && len(call.Args) == 0 && isStoreStop(call.Fun, kept) {
				return true
			}
		}
		if storeRebound(stmt, kept, token.NoPos) || canEndBeforeStop(stmt) {
			return false
		}
	}
	return false
}

func canEndBeforeStop(node ast.Node) bool {
	ends := false
	ast.Inspect(node, func(node ast.Node) bool {
		if ends {
			return false
		}
		switch node.(type) {
		case *ast.FuncLit:
			return false // Merely defining an unrelated closure executes nothing.
		case *ast.CallExpr, *ast.ReturnStmt, *ast.BranchStmt, *ast.IfStmt, *ast.ForStmt,
			*ast.RangeStmt, *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt, *ast.GoStmt:
			ends = true
		}
		return !ends
	})
	return ends
}

func callsParallel(body *ast.BlockStmt) bool {
	parallel := false
	ast.Inspect(body, func(node ast.Node) bool {
		if parallel {
			return false
		}
		if _, nested := node.(*ast.FuncLit); nested {
			return false
		}
		if call, ok := node.(*ast.CallExpr); ok {
			if method, ok := call.Fun.(*ast.SelectorExpr); ok && method.Sel.Name == "Parallel" {
				parallel = true
			}
		}
		return !parallel
	})
	return parallel
}

// handsBack reports whether fn returns the store kept in kept, or a value built from it: the
// variable kept is rooted in, and every variable assigned a value that names one of those (a
// composite literal that holds it, a call it is passed to, a closure that returns it), followed
// to the end, and then whether one of fn's own return statements names one of them. A method's
// result on one of them (registry.List()) is not the store.
func handsBack(fn *ast.FuncDecl, kept ast.Expr) bool {
	root := rootObject(kept)
	if root == nil {
		return false
	}
	held := map[*ast.Object]bool{root: true}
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
				if object := rootObject(target); object != nil && object.Name != "_" && !held[object] {
					held[object] = true
					grown = true
				}
			}
			return true
		})
	}
	return returnsHeld(fn.Type, fn.Body, held)
}

// rootObject is the local binding expr is rooted in: x's object for x, x.f, x[i] and *x.
func rootObject(expr ast.Expr) *ast.Object {
	switch expr := expr.(type) {
	case *ast.Ident:
		return expr.Obj
	case *ast.SelectorExpr:
		return rootObject(expr.X)
	case *ast.IndexExpr:
		return rootObject(expr.X)
	case *ast.StarExpr:
		return rootObject(expr.X)
	case *ast.ParenExpr:
		return rootObject(expr.X)
	}
	return nil
}

// names reports whether node's value can hold one of held (handsBack).
func names(node ast.Node, held map[*ast.Object]bool) bool {
	found := false
	ast.Inspect(node, func(node ast.Node) bool {
		if found {
			return false
		}
		switch node := node.(type) {
		case *ast.Ident:
			found = held[node.Obj]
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
func returnsHeld(fn *ast.FuncType, body *ast.BlockStmt, held map[*ast.Object]bool) bool {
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
					found = found || slices.ContainsFunc(field.Names, func(name *ast.Ident) bool { return held[name.Obj] })
				}
			}
		}
		return !found
	})
	return found
}

// Recognized direct store opens in this package's *_test.go function bodies must register a
// proven stop, or hand the store back from a helper checked by the runtime inventory. The walk
// must find opens, and each helper named by storeOpeningRigs must contain a recognized open.
// A watcher left running can outlive its test (TestTheRigsStopTheWatchersOfTheStoresTheyOpen).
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
			{"a registration after a cleanup argument calls setup now", imports + "func TestA(t *testing.T) {\n\tr, err := store.Open(t.Context(), nil)\n\tif err != nil { t.Fatal(err) }\n\tt.Cleanup(laterSetup(t))\n\tt.Cleanup(r.StopWatch)\n}\n", 1},
			{"a registration after a deferred target calls setup now", imports + "func TestA(t *testing.T) {\n\tr, _ := store.Open(t.Context(), nil)\n\tdefer laterSetup(t)()\n\tt.Cleanup(r.StopWatch)\n}\n", 1},
			{"a registration after a cleanup method receiver calls setup now", imports + "func TestA(t *testing.T) {\n\tr, _ := store.Open(t.Context(), nil)\n\tt.Cleanup(getRig(t).Close)\n\tt.Cleanup(r.StopWatch)\n}\n", 1},
			{"a captured outer store reopened by a loop", imports + "func TestA(t *testing.T) {\n\tvar r *store.Registry\n\tfor range 2 { r, _ = store.Open(t.Context(), nil); t.Cleanup(func() { r.StopWatch() }) }\n}\n", 1},
			{"a captured outer store reopened by repeated closure calls", imports + "func TestA(t *testing.T) {\n\tvar r *store.Registry\n\topen := func() { r, _ = store.Open(t.Context(), nil); t.Cleanup(func() { r.StopWatch() }) }\n\topen()\n\topen()\n}\n", 1},
			{"a captured store rebound by range assignment", imports + "func TestA(t *testing.T) {\n\tr, _ := store.Open(t.Context(), nil)\n\tt.Cleanup(func() { r.StopWatch() })\n\tfor _, r = range others {}\n}\n", 1},
			{"a parent's same-named variable after its child's own open", imports + "func TestA(t *testing.T) {\n\tvar r *store.Registry\n\tt.Run(\"a\", func(t *testing.T) { r, _ := store.Open(t.Context(), nil); _ = r })\n\tt.Cleanup(r.StopWatch)\n}\n", 1},
			{"a parent's same-named selector root after its child's own open", imports + "func TestA(t *testing.T) {\n\tvar d deps\n\tt.Run(\"a\", func(t *testing.T) { var d deps; d.registry, _ = store.Open(t.Context(), nil) })\n\tt.Cleanup(d.registry.StopWatch)\n}\n", 1},
			{"a rebound store in a cleanup literal", imports + "func TestA(t *testing.T) {\n\tr, _ := store.Open(t.Context(), nil)\n\tt.Cleanup(func() { r = other; r.StopWatch() })\n}\n", 1},
			{"a store rebound before method capture", imports + "func TestA(t *testing.T) {\n\tr, _ := store.Open(t.Context(), nil)\n\tr = other\n\tt.Cleanup(r.StopWatch)\n}\n", 1},
			{"a captured store rebound after registration", imports + "func TestA(t *testing.T) {\n\tr, _ := store.Open(t.Context(), nil)\n\tt.Cleanup(func() { r.StopWatch() })\n\tr = other\n}\n", 1},
			{"a shadowed store's method value", imports + "func TestA(t *testing.T) {\n\tr, _ := store.Open(t.Context(), nil)\n\t{ r := other; t.Cleanup(r.StopWatch) }\n\t_ = r\n}\n", 1},
			{"a shadowed selector root", imports + "func TestA(t *testing.T) {\n\tvar d deps\n\td.registry, _ = store.Open(t.Context(), nil)\n\t{ d := other; t.Cleanup(d.registry.StopWatch) }\n}\n", 1},
			{"a rebound selector root", imports + "func TestA(t *testing.T) {\n\tvar d deps\n\td.registry, _ = store.Open(t.Context(), nil)\n\td = other\n\tt.Cleanup(d.registry.StopWatch)\n}\n", 1},
			{"a never-called nested closure", imports + "func TestA(t *testing.T) {\n\tr, _ := store.Open(t.Context(), nil)\n\tt.Cleanup(func() { _ = func() { r.StopWatch() } })\n}\n", 1},
			{"a conditional stop", imports + "func TestA(t *testing.T) {\n\tr, _ := store.Open(t.Context(), nil)\n\tt.Cleanup(func() { if condition { r.StopWatch() } })\n}\n", 1},
			{"an early return before the stop", imports + "func TestA(t *testing.T) {\n\tr, _ := store.Open(t.Context(), nil)\n\tt.Cleanup(func() { if condition { return }; r.StopWatch() })\n}\n", 1},
			{"a conditional registration", imports + "func TestA(t *testing.T) {\n\tr, _ := store.Open(t.Context(), nil)\n\tif condition { t.Cleanup(r.StopWatch) }\n}\n", 1},
			{"a registration after a fatal-capable step", imports + "func TestA(t *testing.T) {\n\tr, err := store.Open(t.Context(), nil)\n\tif err != nil { t.Fatal(err) }\n\tlaterSetup(t)\n\tt.Cleanup(r.StopWatch)\n}\n", 1},
			{"a registration after a later setup's error guard", imports + "func TestA(t *testing.T) {\n\tr, err := store.Open(t.Context(), nil)\n\tif err != nil { t.Fatal(err) }\n\tif err = laterSetup(t); err != nil { t.Fatal(err) }\n\tt.Cleanup(r.StopWatch)\n}\n", 1},
			{"a shadowed binding inside a cleanup", imports + "func TestA(t *testing.T) {\n\tr, _ := store.Open(t.Context(), nil)\n\tt.Cleanup(func() { r := other; r.StopWatch() })\n}\n", 1},
			{"a shadowed selector inside a cleanup", imports + "func TestA(t *testing.T) {\n\tvar d deps\n\td.registry, _ = store.Open(t.Context(), nil)\n\tt.Cleanup(func() { d := other; d.registry.StopWatch() })\n}\n", 1},
			{"a parent capturing before its parallel child opens", imports + "func TestA(t *testing.T) {\n\tvar r *store.Registry\n\tt.Run(\"a\", func(t *testing.T) { t.Parallel(); r, _ = store.Open(t.Context(), nil) })\n\tt.Cleanup(r.StopWatch)\n}\n", 1},
			{"a captured store declared anew inside a loop", imports + "func TestA(t *testing.T) {\n\tfor range 2 { r, _ := store.Open(t.Context(), nil); t.Cleanup(func() { r.StopWatch() }) }\n}\n", 0},
			{"an unrelated method value before the stop registration", imports + "func TestA(t *testing.T) {\n\tr, _ := store.Open(t.Context(), nil)\n\tt.Cleanup(other.Close)\n\tt.Cleanup(r.StopWatch)\n}\n", 0},
			{"an unrelated cleanup literal before the stop registration", imports + "func TestA(t *testing.T) {\n\tr, _ := store.Open(t.Context(), nil)\n\tt.Cleanup(func() { unrelated() })\n\tt.Cleanup(r.StopWatch)\n}\n", 0},
			{"an unrelated closure before the stop in a cleanup", imports + "func TestA(t *testing.T) {\n\tr, _ := store.Open(t.Context(), nil)\n\tt.Cleanup(func() { _ = func() { unrelated() }; r.StopWatch() })\n}\n", 0},
			{"an unrelated closure between the open and its registration", imports + "func TestA(t *testing.T) {\n\tr, _ := store.Open(t.Context(), nil)\n\tlater := func() { unrelated() }\n\tt.Cleanup(r.StopWatch)\n\t_ = later\n}\n", 0},
			{"a safe rebind after method capture", imports + "func TestA(t *testing.T) {\n\tr, _ := store.Open(t.Context(), nil)\n\tt.Cleanup(r.StopWatch)\n\tr = other\n}\n", 0},
			{"a cleanup beside an unrelated closure", imports + "func TestA(t *testing.T) {\n\tr, _ := store.Open(t.Context(), nil)\n\tt.Cleanup(func() { r.StopWatch(); _ = func() { unrelated() } })\n}\n", 0},
			{"a safe rebind after deferred method capture", imports + "func TestA(t *testing.T) {\n\tr, _ := store.Open(t.Context(), nil)\n\tdefer r.StopWatch()\n\tr = other\n}\n", 0},
			{"a simple deferred literal", imports + "func TestA(t *testing.T) {\n\tr, _ := store.Open(t.Context(), nil)\n\tdefer func() { r.StopWatch() }()\n}\n", 0},
			{"the aliased store's cleanup", "package a\n\nimport (\n\t\"testing\"\n\tst \"github.com/sjawhar/envoy/internal/store\"\n)\n\nfunc TestA(t *testing.T) {\n\tr, err := st.Open(t.Context(), nil)\n\tif err != nil { t.Fatal(err) }\n\tt.Cleanup(r.StopWatch)\n}\n", 0},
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
			t.Run(fixture.what, func(t *testing.T) {
				path := filepath.Join(dir, "a_test.go")
				if err := os.WriteFile(path, []byte(fixture.source), 0o600); err != nil {
					t.Fatal(err)
				}
				if got, _ := unstoppedStoreOpensIn(t, path, map[string]bool{"checkedHelper": true}); len(got) != fixture.want {
					t.Errorf("%s: found %d opens that leave their watchers running (%q), want %d", fixture.what, len(got), got, fixture.want)
				}
			})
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
