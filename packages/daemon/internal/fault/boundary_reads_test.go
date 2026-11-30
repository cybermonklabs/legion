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
	name string
	read func(*types.Info, ast.Node) []boundaryRead
}{
	{"PostgreSQL", postgresReads},
	{"/proc", procErrnoReads},
	{"provider", providerReads},
}

// TestNoCodeOutsideABoundaryPolicyReadsItsCodes checks every daemon package in
// the current build against the compiler's export data (decision_senders_test.go).
// The planted package is checked from source by the same code as the real ones.
func TestNoCodeOutsideABoundaryPolicyReadsItsCodes(t *testing.T) {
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
    if e.Code == "28P01" || errors.As(err, &connected) || pg.SafeToRetry(err) { return true }
    switch e.Code { case "57P01": return true }
    switch err { case unix.ECHILD: return true }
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
			"PostgreSQL: pgconn.PgError.Code", "/proc: unix.ECHILD", "/proc: syscall.ESRCH", "/proc: unix.EPERM", "provider: claim.TurnOutcomeRequest.HTTPStatus"}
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
		ast.Inspect(f, func(n ast.Node) bool {
			if x, ok := n.(ast.Expr); ok && writes[x] {
				return true // still visit the expression's operands
			}
			for _, check := range boundaryChecks {
				for _, r := range check.read(pkg.Info, n) {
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

// procErrnoReads checks comparisons and switch cases, and errno sent to
// errors.Is. Assigning or constructing an errno does not itself judge it.
func procErrnoReads(info *types.Info, n ast.Node) []boundaryRead {
	var exprs []ast.Expr
	switch n := n.(type) {
	case *ast.BinaryExpr:
		switch n.Op {
		case token.EQL, token.NEQ, token.LSS, token.LEQ, token.GTR, token.GEQ:
			exprs = []ast.Expr{n.X, n.Y}
		}
	case *ast.SwitchStmt:
		if n.Tag != nil {
			exprs = append(exprs, n.Tag)
		}
	case *ast.CaseClause:
		exprs = n.List
	case *ast.CallExpr:
		if isFunc(objectOf(info, n.Fun), "errors", "Is") {
			exprs = n.Args
		}
	}
	var found []boundaryRead
	for _, x := range exprs {
		x = ast.Unparen(x)
		// Permit an explicit type conversion around the constant.
		for call, ok := x.(*ast.CallExpr); ok && len(call.Args) == 1 && info.Types[call.Fun].IsType(); call, ok = x.(*ast.CallExpr) {
			x = ast.Unparen(call.Args[0])
		}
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

// providerReads checks the outcome types used for provider decisions. The shim
// and stream frame types carry the wire value but do not judge it.
func providerReads(info *types.Info, n ast.Node) []boundaryRead {
	s, ok := n.(*ast.SelectorExpr)
	if !ok || s.Sel.Name != "HTTPStatus" || selectedField(info, s) == nil {
		return nil
	}
	for _, row := range []struct{ pkg, name string }{
		{"claim", "TurnOutcomeRequest"}, {"supervise", "RequestTurnOutcome"}, {"supervise", "StreamPromptResult"},
	} {
		if fieldOf(info, s, daemonModule+"/internal/"+row.pkg, row.name) {
			return []boundaryRead{{s.Sel.Pos(), row.pkg + "." + row.name + ".HTTPStatus"}}
		}
	}
	return nil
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
