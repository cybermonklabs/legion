package gatewalk

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

const (
	module    = "github.com/sjawhar/legion/daemon"
	pgPath    = module + "/internal/platform/pg"
	storePath = module + "/internal/store"
	pgxPath   = "github.com/jackc/pgx/v5"
	reportDir = "internal/app/admincmd"
)

var openers = map[string][]string{
	pgPath:    {"Open"},
	storePath: {"NewPool", "Open", "OpenGated"},
}

// A name here is found on any receiver, so no other method of the module may share it.
var ungated = []string{"AcquireUngated", "ExecUngated", "MigrateUngated", "TakeEpoch"}

var (
	readOnlyReports = []string{"readMergeCandidates", "runMergeHistoryReport"}
	transactions    = []string{"BeginTx", "Exec", "Query", "QueryRow", "Transact", "TransactRaw", "TransactScoped", "TransactWith"}
)

var allowed = []string{
	"cmd/legion-store-check: (*check).bootProject uses TakeEpoch",
	"cmd/legion-store-check: (*check).open uses store.OpenGated",
	"cmd/legion-store-check: (*check).openCopy uses store.OpenGated",
	"cmd/migration-rollback-check: applyReplayMigrations uses pg.Open",
	"internal/agentsession/sessionlog: Open uses pg.Open",
	"internal/daemon: run uses TakeEpoch",
	"internal/daemon: run uses store.OpenGated",
	"internal/platform/pg: (*Pool).Ping uses AcquireUngated",
	"internal/platform/pg: (*Pool).TakeEpoch uses AcquireUngated",
	"internal/platform/pg: (*Pool).WaysBack uses MigrateUngated",
	"internal/platform/pg: (*Pool).applyMigration uses MigrateUngated",
	"internal/platform/pg: (*Pool).rawText uses AcquireUngated",
	"internal/store: Open uses store.OpenGated",
	"internal/store: OpenGated uses pg.Open",
	"internal/store: concurrently uses ExecUngated",
	"internal/waysback: (*runner).run uses pg.Open",
	"internal/waysback: pinnedPool uses pg.Open",
}

type use struct {
	what string
	at   token.Pos
}

func TestOnlyTheListedCodeOpensTheDatabaseOrWritesPastTheLeaderGate(t *testing.T) {
	t.Parallel()
	root := filepath.Join(testcheckout.RepositoryRoot(t), "packages/daemon")
	fset := token.NewFileSet()
	var found []use
	if err := filepath.WalkDir(root, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		dir, err := filepath.Rel(root, name)
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if dir == "internal/testpg" || entry.Name() == "testdata" || dir != "." && holdsModule(name) {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		found = append(found, usesIn(filepath.ToSlash(filepath.Dir(dir)), file)...)
		return nil
	}); err != nil {
		t.Fatalf("UNKNOWN: read the daemon's source: %v", err)
	}
	for _, problem := range compare(found, fset) {
		t.Error(problem)
	}
}

func holdsModule(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, "go.mod"))
	return err == nil
}

func compare(found []use, fset *token.FileSet) []string {
	places := map[string][]string{}
	for _, use := range found {
		places[use.what] = append(places[use.what], fset.Position(use.at).String())
	}
	var problems []string
	for _, what := range slices.Sorted(maps.Keys(places)) {
		switch at := places[what]; {
		case !slices.Contains(allowed, what):
			problems = append(problems, fmt.Sprintf("%s, at %s: after another boot takes the leader epoch, a write that skips the leader gate still commits. "+
				"Use the gated pool, or list this use in allowed and give its reason in the pull request", what, strings.Join(at, " and ")))
		case len(at) > 1:
			problems = append(problems, fmt.Sprintf("%s %d times, at %s; allowed lists it once", what, len(at), strings.Join(at, " and ")))
		}
	}
	for _, what := range allowed {
		if len(places[what]) == 0 {
			problems = append(problems, fmt.Sprintf("allowed lists a use the source does not hold: %s", what))
		}
	}
	return problems
}

func usesIn(dir string, file *ast.File) []use {
	var found []use
	imported := map[string]string{}
	for importPath := range openers {
		for _, spec := range importsOf(file, importPath) {
			name := path.Base(importPath)
			if spec.Name != nil {
				name = spec.Name.Name
			}
			if name == "." {
				found = append(found, use{dir + ": a dot import hides the uses of " + importPath, spec.Pos()})
			}
			imported[name] = importPath
		}
	}
	own := module + "/" + dir
	for _, decl := range file.Decls {
		where, body := "a package-level declaration", ast.Node(decl)
		if fn, ok := decl.(*ast.FuncDecl); ok {
			if fn.Body == nil {
				continue
			}
			where, body = funcName(fn), fn.Body
			if dir == reportDir && slices.Contains(readOnlyReports, where) {
				for _, at := range transactionsIn(file, fn) {
					found = append(found, use{dir + ": " + where + " uses " + at.what, at.at})
				}
			}
		}
		add := func(what string, at token.Pos) {
			found = append(found, use{dir + ": " + where + " uses " + what, at})
		}
		var visit func(node ast.Node) bool
		visit = func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.SelectorExpr:
				if slices.Contains(ungated, node.Sel.Name) {
					add(node.Sel.Name, node.Sel.Pos())
				}
				if x, ok := ast.Unparen(node.X).(*ast.Ident); ok && slices.Contains(openers[imported[x.Name]], node.Sel.Name) {
					add(path.Base(imported[x.Name])+"."+node.Sel.Name, node.Sel.Pos())
				}
				ast.Inspect(node.X, visit)
				return false
			case *ast.KeyValueExpr:
				if _, field := node.Key.(*ast.Ident); field {
					ast.Inspect(node.Value, visit)
					return false
				}
			case *ast.Field:
				ast.Inspect(node.Type, visit)
				return false
			case *ast.Ident:
				if slices.Contains(openers[own], node.Name) {
					add(path.Base(own)+"."+node.Name, node.Pos())
				}
			}
			return true
		}
		ast.Inspect(body, visit)
	}
	return found
}

func transactionsIn(file *ast.File, fn *ast.FuncDecl) []use {
	pgx := ""
	for _, spec := range importsOf(file, pgxPath) {
		pgx = "pgx"
		if spec.Name != nil {
			pgx = spec.Name.Name
		}
	}
	isPGX := func(expr ast.Expr, name string) bool {
		sel, ok := expr.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != name || pgx == "" {
			return false
		}
		x, ok := sel.X.(*ast.Ident)
		return ok && x.Name == pgx && len(bindings(fn, pgx)) == 0
	}
	readOnly := map[*ast.SelectorExpr]bool{}
	var found []use
	ast.Inspect(fn.Body, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.CallExpr:
			if sel, ok := ast.Unparen(node.Fun).(*ast.SelectorExpr); ok && len(node.Args) == 4 {
				readOnly[sel] = setsReadOnly(node.Args[2], isPGX)
			}
		case *ast.SelectorExpr:
			if !slices.Contains(transactions, node.Sel.Name) {
				return true
			}
			x, _ := ast.Unparen(node.X).(*ast.Ident)
			if x != nil {
				types := bindings(fn, x.Name)
				if len(types) > 0 && !slices.ContainsFunc(types, func(typ ast.Expr) bool { return !isPGX(typ, "Tx") }) {
					return true
				}
			}
			what := node.Sel.Name
			if x != nil {
				what = x.Name + "." + what
			}
			if readOnly[node] {
				what += " READ ONLY"
			}
			found = append(found, use{what, node.Sel.Pos()})
		}
		return true
	})
	return found
}

func setsReadOnly(options ast.Expr, isPGX func(ast.Expr, string) bool) bool {
	literal, ok := ast.Unparen(options).(*ast.CompositeLit)
	if !ok || !isPGX(literal.Type, "TxOptions") {
		return false
	}
	return slices.ContainsFunc(literal.Elts, func(elem ast.Expr) bool {
		field, ok := elem.(*ast.KeyValueExpr)
		if !ok {
			return false
		}
		key, ok := field.Key.(*ast.Ident)
		return ok && key.Name == "AccessMode" && isPGX(ast.Unparen(field.Value), "ReadOnly")
	})
}

// bindings holds the declared type of each thing fn names name, nil for one declared without a type.
func bindings(fn *ast.FuncDecl, name string) []ast.Expr {
	var types []ast.Expr
	bind := func(typ ast.Expr, names ...ast.Expr) {
		for _, bound := range names {
			if ident, ok := bound.(*ast.Ident); ok && ident.Name == name {
				types = append(types, typ)
			}
		}
	}
	ast.Inspect(fn, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.Field:
			for _, field := range node.Names {
				bind(node.Type, field)
			}
		case *ast.AssignStmt:
			if node.Tok == token.DEFINE {
				bind(nil, node.Lhs...)
			}
		case *ast.RangeStmt:
			if node.Tok == token.DEFINE {
				bind(nil, node.Key, node.Value)
			}
		case *ast.ValueSpec:
			for _, value := range node.Names {
				bind(node.Type, value)
			}
		case *ast.TypeSpec:
			bind(nil, node.Name)
		}
		return true
	})
	return types
}

func importsOf(file *ast.File, importPath string) []*ast.ImportSpec {
	return slices.DeleteFunc(slices.Clone(file.Imports), func(spec *ast.ImportSpec) bool {
		got, err := strconv.Unquote(spec.Path.Value)
		return err != nil || got != importPath
	})
}

func funcName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	recv, pointer := fn.Recv.List[0].Type, ""
	if star, ok := recv.(*ast.StarExpr); ok {
		recv, pointer = star.X, "*"
	}
	switch generic := recv.(type) {
	case *ast.IndexExpr:
		recv = generic.X
	case *ast.IndexListExpr:
		recv = generic.X
	}
	if ident, ok := recv.(*ast.Ident); ok {
		return "(" + pointer + ident.Name + ")." + fn.Name.Name
	}
	return fn.Name.Name
}

func TestTheRuleFindsEachWayPastTheLeaderGate(t *testing.T) {
	t.Parallel()
	const imports = `import (
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
)
`
	for _, tc := range []struct {
		name, dir, source string
		want              []string
	}{
		{"an opener in a package that lists none", "internal/workflow",
			imports + `func f() { pg.Open(); store.Open(); store.NewPool() }`,
			[]string{"internal/workflow: f uses pg.Open", "internal/workflow: f uses store.NewPool", "internal/workflow: f uses store.Open"}},
		{"an opener under another import name", "internal/workflow",
			`import db "github.com/sjawhar/legion/daemon/internal/store"
func f() { db.OpenGated() }`,
			[]string{"internal/workflow: f uses store.OpenGated"}},
		{"a dot import", "internal/workflow",
			`import . "github.com/sjawhar/legion/daemon/internal/store"
func f() { OpenGated() }`,
			[]string{"internal/workflow: a dot import hides the uses of " + storePath}},
		{"an opener kept in a variable", "internal/workflow",
			imports + `var open = store.OpenGated
func (r *runner[T]) f() { dial := (pg).Open; pg := 1; _, _ = dial, pg }`,
			[]string{"internal/workflow: (*runner).f uses pg.Open", "internal/workflow: a package-level declaration uses store.OpenGated"}},
		{"the package's own opener by its bare name", "internal/store",
			`func f() { open := OpenGated; open() }
type options struct{ Open bool }
var defaults = options{Open: true}`,
			[]string{"internal/store: f uses store.OpenGated"}},
		{"an ungated method on any receiver", "internal/workflow",
			imports + `func f(conn interface{ ExecUngated() }) { conn.ExecUngated(); run((*pg.Pool).AcquireUngated); pool().session.MigrateUngated(); s.PG().TakeEpoch() }`,
			[]string{"internal/workflow: f uses AcquireUngated", "internal/workflow: f uses ExecUngated",
				"internal/workflow: f uses MigrateUngated", "internal/workflow: f uses TakeEpoch"}},
		{"a report that reads in a read-only transaction", reportDir,
			imports + `func readMergeCandidates() {
	store.TransactWith(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) { tx.QueryRow() })
}`,
			[]string{reportDir + ": readMergeCandidates uses store.TransactWith READ ONLY"}},
		{"a report that writes", reportDir,
			imports + `func runMergeHistoryReport() {
	store.TransactWith(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadWrite}, nil)
	pg.TransactRaw()
	st.Pool().Exec()
}`,
			[]string{reportDir + ": runMergeHistoryReport uses Exec", reportDir + ": runMergeHistoryReport uses pg.TransactRaw",
				reportDir + ": runMergeHistoryReport uses store.TransactWith"}},
		{"a report whose transaction's name is rebound to a pool", reportDir,
			imports + `func runMergeHistoryReport(tx pgx.Tx) {
	if tx := st.Pool(); tx != nil { tx.Exec() }
}`,
			[]string{reportDir + ": runMergeHistoryReport uses tx.Exec"}},
		{"a report whose read-only mode comes from a shadowed name", reportDir,
			imports + `func runMergeHistoryReport() {
	pgx := modes{ReadOnly: "read write"}
	store.TransactWith(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, nil)
}`,
			[]string{reportDir + ": runMergeHistoryReport uses store.TransactWith"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			file, err := parser.ParseFile(token.NewFileSet(), "planted.go", "package planted\n"+tc.source, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, use := range usesIn(tc.dir, file) {
				got = append(got, use.what)
			}
			slices.Sort(got)
			if !slices.Equal(got, tc.want) {
				t.Errorf("found\n\t%s\nwant\n\t%s", strings.Join(got, "\n\t"), strings.Join(tc.want, "\n\t"))
			}
		})
	}
}

func TestTheListHoldsInBothDirections(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	var listed []use
	for _, what := range allowed {
		listed = append(listed, use{what: what})
	}
	if problems := compare(listed, fset); len(problems) != 0 {
		t.Fatalf("the listed uses, once each, are refused: %q", problems)
	}
	for name, found := range map[string][]use{
		"an unlisted use":              append(slices.Clone(listed), use{what: "internal/workflow: f uses pg.Open"}),
		"a listed use, a second time":  append(slices.Clone(listed), listed[0]),
		"a listed use the source lost": listed[1:],
	} {
		if problems := compare(found, fset); len(problems) != 1 {
			t.Errorf("%s gives the problems %q, want one", name, problems)
		}
	}
}
