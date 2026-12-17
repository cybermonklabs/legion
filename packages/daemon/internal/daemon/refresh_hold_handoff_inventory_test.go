package daemon

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// unheardWriter is the one function that writes a telling its owner did not take on the held
// role's issue and alerts it, which every undelivered ending of a notice calls.
const unheardWriter = "writeUnheardTelling"

// unheardSource is every non-test Go file of this package, parsed.
func unheardSource(t *testing.T) (*token.FileSet, []*ast.File) {
	t.Helper()
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("list this package's source: %v", err)
	}
	fset := token.NewFileSet()
	var files []*ast.File
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		files = append(files, file)
	}
	if len(files) == 0 {
		t.Fatal("read no Go source of this package")
	}
	return fset, files
}

// callsNamed is whether node holds a call of a function or method named name.
func callsNamed(node ast.Node, name string) bool {
	found := false
	ast.Inspect(node, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return !found
		}
		found = found || calleeName(call) == name
		return !found
	})
	return found
}

// calleeName is the name of the function or method call calls, "" for any other callee.
func calleeName(call *ast.CallExpr) string {
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		return fun.Name
	case *ast.SelectorExpr:
		return fun.Sel.Name
	}
	return ""
}

// namesIdent is whether node names the identifier name, alone or as a selector's field.
func namesIdent(node ast.Node, name string) bool {
	found := false
	ast.Inspect(node, func(n ast.Node) bool {
		if ident, ok := n.(*ast.Ident); ok && ident.Name == name {
			found = true
		}
		return !found
	})
	return found
}

// isIdent is whether expr is the identifier name alone.
func isIdent(expr ast.Expr, name string) bool {
	ident, ok := expr.(*ast.Ident)
	return ok && ident.Name == name
}

// architectEnding is whether call ends a notice undelivered to its architect: the write of how it
// ended for the architect (noReaderNoticeEnded, noReaderRecordEnded with store.NoReaderArchitect),
// which every such ending makes, whatever kind the notice is.
func architectEnding(call *ast.CallExpr) bool {
	fun, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || (fun.Sel.Name != "noReaderNoticeEnded" && fun.Sel.Name != "noReaderRecordEnded") {
		return false
	}
	return slices.ContainsFunc(call.Args, func(arg ast.Expr) bool {
		selector, ok := arg.(*ast.SelectorExpr)
		if !ok {
			return false
		}
		pkg, ok := selector.X.(*ast.Ident)
		return ok && pkg.Name == "store" && selector.Sel.Name == "NoReaderArchitect"
	})
}

// writtenBefore is whether the statement list that holds the statement on path, innermost first,
// calls the writer before that statement.
func writtenBefore(path []ast.Node) bool {
	for i := len(path) - 2; i >= 0; i-- {
		var list []ast.Stmt
		switch block := path[i].(type) {
		case *ast.BlockStmt:
			list = block.List
		case *ast.CaseClause:
			list = block.Body
		default:
			continue
		}
		at := slices.IndexFunc(list, func(stmt ast.Stmt) bool { return ast.Node(stmt) == path[i+1] })
		if at < 0 {
			continue
		}
		return slices.ContainsFunc(list[:at], func(stmt ast.Stmt) bool { return callsNamed(stmt, unheardWriter) })
	}
	return false
}

// Every place the daemon ends a notice undelivered to its owner calls the writer of a telling its
// owner did not take before it ends the row. The endings are read from the package's own source,
// not listed here: each write of how a notice ended for its architect (noReaderNoticeEnded and
// noReaderRecordEnded with store.NoReaderArchitect), finishRefused's branch for a message the
// listener refused, gated on the owner's notice row, and deliverNotice's check of an owner whose
// claim is suspended, before the wake and the fence. The one ending exempt is the row deleted under
// its lease (errNoticeRowGone): a drop of a catch-up or a changes request, or another run's lease,
// took the row, so this run ends nothing. A new ending without the call fails the test. Every hand
// of a notice to the controller (handToController) takes a disk notice alone (diskNotice), so no
// telling of a held refresh reaches the controller.
func TestAHeldRefreshTellsItsOwnerAtEveryUndeliveredEndingOfANotice(t *testing.T) {
	t.Parallel()
	fset, files := unheardSource(t)
	var endings, exempt, missing, handed []string
	var refusedBranch, suspendedCheck bool
	for _, file := range files {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			var path []ast.Node
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if n == nil {
					path = path[:len(path)-1]
					return true
				}
				path = append(path, n)
				call, isCall := n.(*ast.CallExpr)
				if !isCall {
					return true
				}
				where := fn.Name.Name + " at " + fset.Position(call.Pos()).String()
				if calleeName(call) == "handToController" && (len(call.Args) < 2 || !isIdent(call.Args[1], "diskNotice")) {
					handed = append(handed, where)
				}
				if !architectEnding(call) {
					return true
				}
				rowGone := slices.ContainsFunc(path, func(node ast.Node) bool {
					branch, isIf := node.(*ast.IfStmt)
					return isIf && namesIdent(branch.Cond, "errNoticeRowGone")
				})
				switch {
				case rowGone:
					exempt = append(exempt, where)
				case writtenBefore(path):
					endings = append(endings, where)
				default:
					missing = append(missing, where)
				}
				return true
			})
			switch fn.Name.Name {
			case "finishRefused":
				refusedBranch = refusedWritesTheOwnersNotice(fn)
			case "deliverNotice":
				suspendedCheck = suspendedOwnerWrittenBeforeTheWake(fn)
			}
		}
	}
	t.Logf("undelivered endings that call the writer: %v", endings)
	if len(missing) != 0 {
		t.Errorf("these endings of a notice undelivered to its architect call no %s: %v", unheardWriter, missing)
	}
	if len(exempt) != 1 {
		t.Errorf("the endings of a row deleted under its lease are %v, want the one of deliverNotice", exempt)
	}
	if len(endings) == 0 {
		t.Error("read no undelivered ending of a notice from this package's source")
	}
	if !refusedBranch {
		t.Errorf("finishRefused's branch for a message the listener refused does not call %s for the owner's notice row", unheardWriter)
	}
	if !suspendedCheck {
		t.Errorf("deliverNotice has no check of an owner whose claim is suspended (waitsOnSuspendedOwner) that calls %s before the wake and the fence", unheardWriter)
	}
	if len(handed) != 0 {
		t.Errorf("these hands of a notice to the controller take more than a disk notice (diskNotice): %v", handed)
	}
}

// refusedWritesTheOwnersNotice is whether finishRefused's branch for a message the listener
// refused (messageRefused) calls the writer under a check that the row is the owner's notice row: a
// condition that names record.OutboxKindNotice, or an assertion of the row's payload to
// record.Notice, which only such a row decodes to.
func refusedWritesTheOwnersNotice(fn *ast.FuncDecl) bool {
	written := false
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		branch, ok := n.(*ast.IfStmt)
		if !ok || !callsNamed(branch.Cond, "messageRefused") {
			return !written
		}
		ast.Inspect(branch.Body, func(inner ast.Node) bool {
			gate, ok := inner.(*ast.IfStmt)
			if ok && (namesIdent(gate.Cond, "OutboxKindNotice") || assertsTheOwnersNotice(gate.Init)) && callsNamed(gate.Body, unheardWriter) {
				written = true
			}
			return !written
		})
		return false
	})
	return written
}

// assertsTheOwnersNotice is whether init, an if statement's init or nil, asserts a value to
// record.Notice.
func assertsTheOwnersNotice(init ast.Stmt) bool {
	found := false
	if init == nil {
		return false
	}
	ast.Inspect(init, func(n ast.Node) bool {
		if assert, ok := n.(*ast.TypeAssertExpr); ok {
			if named, ok := assert.Type.(*ast.SelectorExpr); ok && named.Sel.Name == "Notice" {
				found = true
			}
		}
		return !found
	})
	return found
}

// suspendedOwnerWrittenBeforeTheWake is whether deliverNotice checks for an owner whose claim is
// suspended (waitsOnSuspendedOwner) and calls the writer there, before its wake of a released owner
// (wakeForDelivery) and its fence (earlierNoticeFor).
func suspendedOwnerWrittenBeforeTheWake(fn *ast.FuncDecl) bool {
	var check, wake, fence token.Pos
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.IfStmt:
			if check == token.NoPos && callsNamed(node.Cond, "waitsOnSuspendedOwner") && callsNamed(node.Body, unheardWriter) {
				check = node.Pos()
			}
		case *ast.CallExpr:
			if wake == token.NoPos && callsNamed(node, "wakeForDelivery") {
				wake = node.Pos()
			}
			if fence == token.NoPos && callsNamed(node, "earlierNoticeFor") {
				fence = node.Pos()
			}
		}
		return true
	})
	return check != token.NoPos && wake != token.NoPos && fence != token.NoPos && check < wake && check < fence
}
