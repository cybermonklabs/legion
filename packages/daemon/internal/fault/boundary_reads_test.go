package fault_test

import (
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testtypes"
)

const (
	daemonModule  = "github.com/sjawhar/legion/daemon"
	pgconnPath    = "github.com/jackc/pgx/v5/pgconn"
	pgerrcodePath = "github.com/jackc/pgerrcode"
	unixPath      = "golang.org/x/sys/unix"
)

// boundaryRead is one decision input, at the identifier that reads it.
type boundaryRead struct {
	pos  token.Pos
	name string
}

// boundaryChecks has one row per policy. New boundaries add a row, not a new
// package walk. Each row names an input by its type or declaration, not by the
// spelling of its import or of a local variable that holds it.
var boundaryChecks = []struct {
	name   string
	read   func(*types.Info, ast.Node) []boundaryRead
	exempt func(*types.Info, []ast.Node, boundaryRead) bool
}{
	{name: "PostgreSQL", read: postgresReads},
	{name: "/proc", read: procErrnoReads, exempt: exemptFileErrno},
	{name: "provider", read: providerReads},
}

// TestNoCodeOutsideABoundaryPolicyReadsItsCodes checks every daemon package in
// the current build against the compiler's export data (decision_senders_test.go).
// The planted package is checked from source by the same code as the real ones.
func TestNoCodeOutsideABoundaryPolicyReadsItsCodes(t *testing.T) {
	t.Parallel()
	lookup, err := testtypes.CompiledDependencies("../../...")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	imports := importer.ForCompiler(fset, "gc", lookup)
	t.Run("planted field read", func(t *testing.T) {
		f, err := parser.ParseFile(fset, "internal/supervise/planted_claim_write.go", `package supervise
import (
    "errors"
    sys "syscall"
    pg "github.com/jackc/pgx/v5/pgconn"
    "golang.org/x/sys/unix"
    "github.com/sjawhar/legion/daemon/internal/claim"
)
func plantedClaimWrite(e *pg.PgError, err error, r claim.TurnOutcomeRequest) bool {
    var connected *pg.ConnectError
    e.Code = "write only"
    r.HTTPStatus = 503
    _ = unix.ENOENT // no decision
    carriedStatus := r.HTTPStatus // transport, not a decision
    _ = carriedStatus
    if e.Code == "28P01" || errors.As(err, &connected) || pg.SafeToRetry(err) { return true }
    switch e.Code { case "57P01": return true }
    switch err { case unix.ECHILD: return true }
    switch int((r.HTTPStatus)) { case 500: return true }
    return errors.Is(err, sys.ESRCH) || err == unix.EPERM || r.HTTPStatus == 429
}
`, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		path := daemonModule + "/internal/supervise"
		pkg, err := testtypes.CheckFiles(fset, imports, path, []*ast.File{f})
		if err != nil {
			t.Fatal(err)
		}
		rows := readBoundaryCodes(fset, ".", pkg)
		want := []string{"PostgreSQL: pgconn.PgError.Code", "PostgreSQL: pgconn.ConnectError", "PostgreSQL: pgconn.SafeToRetry",
			"PostgreSQL: pgconn.PgError.Code", "/proc: unix.ECHILD", "provider: claim.TurnOutcomeRequest.HTTPStatus",
			"/proc: syscall.ESRCH", "/proc: unix.EPERM", "provider: claim.TurnOutcomeRequest.HTTPStatus"}
		if len(rows) != len(want) {
			t.Fatalf("planted package: got %d reads, want %d:\n%s", len(rows), len(want), strings.Join(rows, "\n"))
		}
		for i, row := range rows {
			if !strings.HasPrefix(row, path+" internal/supervise/planted_claim_write.go:") || !strings.HasSuffix(row, want[i]) {
				t.Errorf("planted read %d: %s, want %s in %s", i, row, want[i], path)
			}
		}
	})

	cmd := exec.Command("go", "list", "-f", "{{.ImportPath}}\t{{.Dir}}", "../../...")
	out, err := cmd.Output()
	if err != nil {
		if e, ok := err.(*exec.ExitError); ok {
			t.Fatalf("list daemon packages: %v: %s", err, e.Stderr)
		}
		t.Fatal(err)
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	var rows []string
	for pathAndDir := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		path, dir, ok := strings.Cut(pathAndDir, "\t")
		if !ok {
			t.Fatalf("go list returned no directory for %q", pathAndDir)
		}
		if exemptBoundaryPackage(path) {
			continue
		}
		pkg, err := testtypes.CheckPackage(fset, imports, path, dir)
		if err != nil {
			t.Errorf("%v", err)
			continue
		}
		rows = append(rows, readBoundaryCodes(fset, root, pkg)...)
	}
	if len(rows) != 0 {
		t.Errorf("%d reads outside the boundary policies:\n%s", len(rows), strings.Join(rows, "\n"))
	}
}

// These support packages build test inputs, not daemon decisions. They have
// non-test Go files so tests in several packages can share them. The fault
// package itself owns the boundary code reads.
func exemptBoundaryPackage(path string) bool {
	for _, prefix := range []string{"internal/test", "internal/fixture"} {
		if strings.HasPrefix(path, daemonModule+"/"+prefix) {
			return true
		}
	}
	for _, name := range []string{"internal/apifixture", "internal/githubtest", "internal/fault"} {
		full := daemonModule + "/" + name
		if path == full || strings.HasPrefix(path, full+"/") {
			return true
		}
	}
	return false
}

// ENOENT, EACCES and EPERM also describe file operations. The type checker
// cannot tell which path an error came from without following its data flow.
// Exempt only these audited functions, and only for those three errnos.
// ESRCH and ECHILD are process-only even in an exempt function.
var fileErrnoFunctions = map[string]string{
	daemonModule + "/cmd/legion.openSessionFileBeneath":               "open a session file on the tree volume",
	daemonModule + "/cmd/legion.wrapperStartFailure":                  "report a missing executable or interpreter from exec",
	daemonModule + "/internal/launcher.prepareRoleNamespace":          "open the optional test database log",
	daemonModule + "/internal/launcher.mountPointBeneath":             "make a missing file or directory for a mount point",
	"(*" + daemonModule + "/internal/launcher.treeRemoval).remove":    "unlink or reopen a volume entry that may already be gone",
	"(*" + daemonModule + "/internal/launcher.treeRemoval).removeDir": "unlink a directory that may already be gone",
	daemonModule + "/internal/rolefile.removeAt":                      "unlink an entry or try removing it as a directory",
	daemonModule + "/internal/workspace.removeCheckoutMarker":         "unlink an optional checkout marker",
}

func exemptFileErrno(info *types.Info, stack []ast.Node, read boundaryRead) bool {
	_, code, _ := strings.Cut(read.name, ".")
	switch code {
	case "ENOENT", "EACCES", "EPERM":
		for _, parent := range stack {
			if decl, ok := parent.(*ast.FuncDecl); ok {
				fn, _ := info.Defs[decl.Name].(*types.Func)
				return fn != nil && fileErrnoFunctions[fn.FullName()] != ""
			}
		}
	}
	return false
}

// readBoundaryCodes reports each read in source order. Assignment targets and
// literal field keys are writes, not reads. A compound assignment is both.
func readBoundaryCodes(fset *token.FileSet, root string, pkg *testtypes.Package) []string {
	var rows []string
	for _, f := range pkg.Files {
		writes := map[ast.Expr]bool{}
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.AssignStmt:
				if n.Tok == token.ASSIGN {
					for _, x := range n.Lhs {
						writes[ast.Unparen(x)] = true
					}
				}
			case *ast.RangeStmt:
				if n.Tok == token.ASSIGN {
					for _, x := range []ast.Expr{n.Key, n.Value} {
						if x != nil {
							writes[ast.Unparen(x)] = true
						}
					}
				}
			case *ast.CallExpr:
				// A structured log copies the raw answer without judging it.
				if fn, ok := objectOf(pkg.Info, n.Fun).(*types.Func); ok && fn.FullName() == "(*log/slog.Logger).Info" {
					for _, arg := range n.Args {
						writes[ast.Unparen(arg)] = true
					}
				}
			}
			return true
		})
		type site struct {
			boundary string
			boundaryRead
		}
		var sites []site
		ast.PreorderStack(f, nil, func(n ast.Node, stack []ast.Node) bool {
			if x, ok := n.(ast.Expr); ok && writes[x] {
				return true // still visit the expression's operands
			}
			for _, check := range boundaryChecks {
				for _, r := range check.read(pkg.Info, n) {
					if check.exempt != nil && check.exempt(pkg.Info, stack, r) {
						continue
					}
					sites = append(sites, site{check.name, r})
				}
			}
			return true
		})
		slices.SortStableFunc(sites, func(a, b site) int { return int(a.pos - b.pos) })
		for _, s := range sites {
			p := fset.Position(s.pos)
			if rel, err := filepath.Rel(root, p.Filename); err == nil {
				p.Filename = rel
			}
			rows = append(rows, pkg.Types.Path()+" "+p.String()+" "+s.boundary+": "+s.name)
		}
	}
	return rows
}

// postgresReads checks PgError fields, the pgconn retry predicate, a ConnectError
// target of errors.As, and constants from pgerrcode.
func postgresReads(info *types.Info, n ast.Node) []boundaryRead {
	switch n := n.(type) {
	case *ast.SelectorExpr:
		if f := selectedField(info, n); f != nil && inPackage(f, pgconnPath) && fieldOf(info, n, pgconnPath, "PgError") {
			switch f.Name() {
			case "Code", "Severity", "SeverityUnlocalized":
				return []boundaryRead{{n.Sel.Pos(), "pgconn.PgError." + f.Name()}}
			}
		}
	case *ast.Ident:
		obj := info.Uses[n]
		if _, ok := obj.(*types.Const); ok && inPackage(obj, pgerrcodePath) {
			return []boundaryRead{{n.Pos(), "pgerrcode." + obj.Name()}}
		}
		if isFunc(obj, pgconnPath, "SafeToRetry") {
			return []boundaryRead{{n.Pos(), "pgconn.SafeToRetry"}}
		}
	case *ast.CallExpr:
		if isFunc(objectOf(info, n.Fun), "errors", "As") && len(n.Args) == 2 {
			if ptr, ok := types.Unalias(info.TypeOf(n.Args[1])).(*types.Pointer); ok {
				if target, ok := types.Unalias(ptr.Elem()).(*types.Pointer); ok && namedType(target.Elem(), pgconnPath, "ConnectError") {
					return []boundaryRead{{n.Args[1].Pos(), "pgconn.ConnectError"}}
				}
			}
		}
	case *ast.IndexExpr:
		if isFunc(objectOf(info, n.X), "errors", "AsType") {
			if ptr, ok := types.Unalias(info.TypeOf(n.Index)).(*types.Pointer); ok && namedType(ptr.Elem(), pgconnPath, "ConnectError") {
				return []boundaryRead{{n.Index.Pos(), "pgconn.ConnectError"}}
			}
		}
	}
	return nil
}

// comparedOperands returns the explicit inputs of comparisons and expression
// switches. A condition in a tagless switch is visited as its own expression.
func comparedOperands(n ast.Node) []ast.Expr {
	switch n := n.(type) {
	case *ast.BinaryExpr:
		switch n.Op {
		case token.EQL, token.NEQ, token.LSS, token.LEQ, token.GTR, token.GEQ:
			return []ast.Expr{n.X, n.Y}
		}
	case *ast.SwitchStmt:
		if n.Tag != nil {
			return []ast.Expr{n.Tag}
		}
	case *ast.CaseClause:
		return n.List
	}
	return nil
}

// boundaryOperand leaves the field or constant under parentheses and explicit
// type conversions. A function call is not a direct comparison of its input.
func boundaryOperand(info *types.Info, expr ast.Expr) ast.Expr {
	x := ast.Unparen(expr)
	for call, ok := x.(*ast.CallExpr); ok && len(call.Args) == 1 && info.Types[call.Fun].IsType(); call, ok = x.(*ast.CallExpr) {
		x = ast.Unparen(call.Args[0])
	}
	return x
}

// procErrnoReads also checks errno sent to errors.Is. Assigning or
// constructing an errno does not itself judge it.
func procErrnoReads(info *types.Info, n ast.Node) []boundaryRead {
	exprs := comparedOperands(n)
	if n, ok := n.(*ast.CallExpr); ok {
		if isFunc(objectOf(info, n.Fun), "errors", "Is") {
			exprs = n.Args
		}
	}
	var found []boundaryRead
	for _, x := range exprs {
		x = boundaryOperand(info, x)
		obj, ok := objectOf(info, x).(*types.Const)
		if !ok || !(inPackage(obj, "syscall") || inPackage(obj, unixPath)) {
			continue
		}
		switch obj.Name() {
		case "EACCES", "ESRCH", "EPERM", "ENOENT", "ECHILD":
			pos := x.Pos()
			if sel, ok := x.(*ast.SelectorExpr); ok {
				pos = sel.Sel.Pos()
			}
			found = append(found, boundaryRead{pos, obj.Pkg().Name() + "." + obj.Name()})
		}
	}
	return found
}

// providerReads flags comparisons and switches on an outcome field. Passing
// the raw status onward to the policy or a log does not judge it.
func providerReads(info *types.Info, n ast.Node) []boundaryRead {
	var found []boundaryRead
	for _, expr := range comparedOperands(n) {
		if read, ok := providerStatusField(info, boundaryOperand(info, expr)); ok {
			found = append(found, read)
		}
	}
	return found
}

func providerStatusField(info *types.Info, expr ast.Expr) (boundaryRead, bool) {
	s, ok := expr.(*ast.SelectorExpr)
	if !ok || s.Sel.Name != "HTTPStatus" || selectedField(info, s) == nil {
		return boundaryRead{}, false
	}
	for _, row := range []struct{ pkg, name string }{
		{"claim", "TurnOutcomeRequest"}, {"supervise", "RequestTurnOutcome"}, {"supervise", "StreamPromptResult"},
	} {
		if fieldOf(info, s, daemonModule+"/internal/"+row.pkg, row.name) {
			return boundaryRead{s.Sel.Pos(), row.pkg + "." + row.name + ".HTTPStatus"}, true
		}
	}
	return boundaryRead{}, false
}

// fieldOf also recognizes a promoted field of the original struct type.
func fieldOf(info *types.Info, s *ast.SelectorExpr, path, name string) bool {
	selection := info.Selections[s]
	if selection == nil || selection.Kind() != types.FieldVal {
		return false
	}
	typ := selection.Recv()
	for _, idx := range selection.Index()[:len(selection.Index())-1] {
		st, ok := deref(typ).Underlying().(*types.Struct)
		if !ok {
			return false
		}
		typ = st.Field(idx).Type()
	}
	return namedType(deref(typ), path, name)
}

func deref(typ types.Type) types.Type {
	if ptr, ok := types.Unalias(typ).(*types.Pointer); ok {
		return ptr.Elem()
	}
	return typ
}

func selectedField(info *types.Info, s *ast.SelectorExpr) *types.Var {
	if sel := info.Selections[s]; sel != nil && sel.Kind() == types.FieldVal {
		field, _ := sel.Obj().(*types.Var)
		return field
	}
	return nil
}

func namedType(typ types.Type, path, name string) bool {
	n, ok := types.Unalias(typ).(*types.Named)
	return ok && inPackage(n.Obj(), path) && n.Obj().Name() == name
}

func inPackage(obj types.Object, path string) bool {
	return obj != nil && obj.Pkg() != nil && obj.Pkg().Path() == path
}

func isFunc(obj types.Object, path, name string) bool {
	fn, ok := obj.(*types.Func)
	return ok && inPackage(fn, path) && fn.Name() == name
}

func objectOf(info *types.Info, expr ast.Expr) types.Object {
	switch x := ast.Unparen(expr).(type) {
	case *ast.Ident:
		return info.Uses[x]
	case *ast.SelectorExpr:
		return info.Uses[x.Sel]
	}
	return nil
}
