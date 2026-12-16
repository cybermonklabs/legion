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

// heldCopyHandOff is the one function that hands an undelivered telling to the controller, which
// every undelivered ending of a notice calls.
const heldCopyHandOff = "handToController"

// heldCopySource is every non-test Go file of this package, parsed.
func heldCopySource(t *testing.T) (*token.FileSet, []*ast.File) {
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
		switch fun := call.Fun.(type) {
		case *ast.Ident:
			found = found || fun.Name == name
		case *ast.SelectorExpr:
			found = found || fun.Sel.Name == name
		}
		return !found
	})
	return found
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

// handedBefore is whether the statement list that holds the statement on path, innermost first,
// calls the hand-off before that statement.
func handedBefore(path []ast.Node) bool {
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
		return slices.ContainsFunc(list[:at], func(stmt ast.Stmt) bool { return callsNamed(stmt, heldCopyHandOff) })
	}
	return false
}

// Every place the daemon ends a notice undelivered to its owner hands the telling to the controller
// before it ends the row. The endings are read from the package's own source, not listed here: each
// write of how a notice ended for its architect (noReaderNoticeEnded and noReaderRecordEnded with
// store.NoReaderArchitect), finishRefused's branch for a message the listener refused, gated on the
// owner's notice row, and deliverNotice's check of an owner whose claim is suspended, before the
// wake and the fence. The one ending exempt is the row deleted under its lease (errNoticeRowGone):
// a drop of a catch-up or a changes request, or another run's lease, took the row, so this run ends
// nothing. A new ending without the hand-off fails the test.
func TestAHeldRefreshTellsItsOwnerAtEveryUndeliveredEndingOfANotice(t *testing.T) {
	t.Parallel()
	fset, files := heldCopySource(t)
	var endings, exempt, missing []string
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
				if !isCall || !architectEnding(call) {
					return true
				}
				where := fn.Name.Name + " at " + fset.Position(call.Pos()).String()
				rowGone := slices.ContainsFunc(path, func(node ast.Node) bool {
					branch, isIf := node.(*ast.IfStmt)
					return isIf && namesIdent(branch.Cond, "errNoticeRowGone")
				})
				switch {
				case rowGone:
					exempt = append(exempt, where)
				case handedBefore(path):
					endings = append(endings, where)
				default:
					missing = append(missing, where)
				}
				return true
			})
			switch fn.Name.Name {
			case "finishRefused":
				refusedBranch = refusedHandsTheOwnersNotice(fn)
			case "deliverNotice":
				suspendedCheck = suspendedOwnerHandsBeforeTheWake(fn)
			}
		}
	}
	t.Logf("undelivered endings that hand the telling over: %v", endings)
	if len(missing) != 0 {
		t.Errorf("these endings of a notice undelivered to its architect hand nothing to the controller (%s): %v", heldCopyHandOff, missing)
	}
	if len(exempt) != 1 {
		t.Errorf("the endings of a row deleted under its lease are %v, want the one of deliverNotice", exempt)
	}
	if len(endings) == 0 {
		t.Error("read no undelivered ending of a notice from this package's source")
	}
	if !refusedBranch {
		t.Errorf("finishRefused's branch for a message the listener refused does not hand the owner's notice row to the controller (%s)", heldCopyHandOff)
	}
	if !suspendedCheck {
		t.Errorf("deliverNotice has no check of an owner whose claim is suspended (waitsOnSuspendedOwner) that hands the telling to the controller (%s) before the wake and the fence", heldCopyHandOff)
	}
}

// refusedHandsTheOwnersNotice is whether finishRefused's branch for a message the listener
// refused (messageRefused) calls the hand-off under a check that the row is the owner's notice
// row: a condition that names record.OutboxKindNotice, or an assertion of the row's payload to
// record.Notice, which only such a row decodes to.
func refusedHandsTheOwnersNotice(fn *ast.FuncDecl) bool {
	handed := false
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		branch, ok := n.(*ast.IfStmt)
		if !ok || !callsNamed(branch.Cond, "messageRefused") {
			return !handed
		}
		ast.Inspect(branch.Body, func(inner ast.Node) bool {
			gate, ok := inner.(*ast.IfStmt)
			if ok && (namesIdent(gate.Cond, "OutboxKindNotice") || assertsTheOwnersNotice(gate.Init)) && callsNamed(gate.Body, heldCopyHandOff) {
				handed = true
			}
			return !handed
		})
		return false
	})
	return handed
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

// suspendedOwnerHandsBeforeTheWake is whether deliverNotice checks for an owner whose claim is
// suspended (waitsOnSuspendedOwner) and hands the telling over there, before its wake of a
// released owner (wakeForDelivery) and its fence (earlierNoticeFor).
func suspendedOwnerHandsBeforeTheWake(fn *ast.FuncDecl) bool {
	var check, wake, fence token.Pos
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.IfStmt:
			if check == token.NoPos && callsNamed(node.Cond, "waitsOnSuspendedOwner") && callsNamed(node.Body, heldCopyHandOff) {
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
