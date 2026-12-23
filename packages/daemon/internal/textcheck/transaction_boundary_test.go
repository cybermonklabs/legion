package textcheck

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testcheckout"
	"golang.org/x/tools/go/packages"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	modulePath = "github.com/sjawhar/legion/daemon"
	pgxPath    = "github.com/jackc/pgx/v5"
	typedPath  = modulePath + "/internal/platform/pg"
)

var transactionOpeners = []string{"BeginFunc", "BeginTxFunc"}

var connectionTakers = []string{"Begin", "BeginTx", "BeginRaw", "Acquire", "AcquireFunc", "Conn"}

var statementRunners = []string{"Exec", "ExecParams", "ExecPrepared", "ExecBatch", "SendBatch", "CopyFrom", "CopyTo",
	"Prepare", "Deallocate", "DeallocateAll", "Query", "QueryRow", "QueryFunc",
	"QueryText", "QueryRowText", "ExecText", "ExecContext", "QueryContext", "QueryRowContext", "PrepareContext",
	"StartPipeline"}

type allowance struct {
	pkg, function, rule string
	count               int
}

var allowances = []allowance{
	{"internal/platform/pg", "TransactRaw", "R2", 1},
	{"internal/platform/pg", "(*Pool).BeginRaw", "R2", 1},
	{"internal/platform/pg", "(begins).BeginTx", "R2", 1},
	{"internal/platform/pg", "(*Pool).acquire", "R2", 1},
	{"internal/platform/pg", "(*Pool).QueryText", "R2", 1},
	{"internal/platform/pg", "(*Pool).QueryText", "R3", 1},
	{"internal/platform/pg", "(*Pool).QueryRowText", "R2", 1},
	{"internal/platform/pg", "(*Pool).QueryRowText", "R3", 1},
	{"internal/platform/pg", "(*Pool).ExecText", "R2", 1},
	{"internal/platform/pg", "(*Pool).ExecText", "R3", 1},
	{"internal/platform/pg", "(*Pool).Ping", "R2", 1},
	{"internal/platform/pg", "(*Conn).BeginTx", "R2", 1},
	{"internal/platform/pg", "(*Conn).Exec", "R3", 1},
	{"internal/platform/pg", "(*SessionStoreConn).BeginTx", "R2", 1},
	{"internal/platform/pg", "(*sessionBegin).BeginTx", "R2", 2},
	{"internal/store", "(*Pool).BeginTx", "R2", 1},
	{"internal/store", "(*Pool).Query", "R3", 1},
	{"internal/store", "(*Pool).QueryRow", "R3", 1},
	{"internal/store", "(*Pool).Exec", "R3", 1},
	{"internal/platform/pg", "(*Session).Migrate", "R1", 1},
	{"internal/platform/pg", "(*Pool).applyMigration", "R3", 2},
	{"internal/platform/pg", "widenSchemaVersion", "R3", 2},
	{"internal/platform/pg", "versionRecorded", "R3", 1},
	{"internal/platform/pg", "SchemaVersionExists", "R3", 1},
	{"internal/platform/pg", "TryLock", "R3", 1},
	{"internal/platform/pg", "Unlock", "R3", 1},
	{"internal/platform/pg", "(*Session).TryLock", "R3", 1},
	{"internal/platform/pg", "(*Session).Unlock", "R3", 1},
	{"internal/platform/pg", "(*Session).end", "R3", 3},
	{"internal/store", "concurrently", "R3", 1},
}

var excludedPackages = map[string]string{
	"internal/ompsessions": "one connection, and no second one to read an outcome on",
}

func linkedPackages(ctx context.Context, dir string) ([]string, error) {
	list := exec.CommandContext(ctx, "go", "list", "-deps", "-f", "{{.ImportPath}}", "./cmd/legion")
	list.Dir = dir
	list.WaitDelay = time.Second
	out, err := list.Output()
	if err != nil {
		return nil, fmt.Errorf("go list -deps ./cmd/legion: %w", err)
	}
	var own []string
	for _, path := range strings.Fields(string(out)) {
		if strings.HasPrefix(path, modulePath+"/") {
			own = append(own, path)
		}
	}
	return own, nil
}

func boundaryLines(t *testing.T, dir string) ([]string, error) {
	expected, err := linkedPackages(testwait.Context(t), dir)
	if err != nil {
		return nil, fmt.Errorf("UNKNOWN: %w", err)
	}
	if len(expected) == 0 {
		return nil, errors.New("UNKNOWN: go list named no package of the module")
	}
	loadSpan := testwait.Span(15 * time.Minute)
	cfg := &packages.Config{
		Context: testwait.Context(t, loadSpan),
		Mode:    packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo,
		Dir:     dir,
	}
	var loaded []*packages.Package
	testwait.Returns(t, "go/packages to load and type-check the daemon's linked packages", func() {
		loaded, err = packages.Load(cfg, expected...)
	}, loadSpan)
	errored := 0
	for _, pkg := range loaded {
		if len(pkg.Errors) > 0 {
			errored++
		}
	}
	if err != nil || errored > 0 || len(loaded) < len(expected) {
		summary := fmt.Sprintf("UNKNOWN: loaded %d of %d packages, %d with errors", len(loaded), len(expected), errored)
		if err != nil {
			summary += ": " + err.Error()
		}
		for _, pkg := range loaded {
			for _, loadErr := range pkg.Errors {
				summary += "\n  " + loadErr.Error()
			}
		}
		return nil, errors.New(summary)
	}

	tx, err := pgxTx(loaded)
	if err != nil {
		return nil, fmt.Errorf("UNKNOWN: %w", err)
	}
	typed, err := typedTx(loaded)
	if err != nil {
		return nil, fmt.Errorf("UNKNOWN: %w", err)
	}
	named := namedBodies(loaded)
	calls := map[allowanceKey][]string{}
	var lines []string
	for _, pkg := range loaded {
		within := strings.TrimPrefix(pkg.PkgPath, modulePath+"/")
		if _, excluded := excludedPackages[within]; excluded {
			continue
		}
		for _, file := range pkg.Syntax {
			path := relativePath(dir, pkg.Fset.Position(file.Pos()).Filename)
			for _, decl := range file.Decls {
				function := declName(decl)
				direct := directCallNames(decl)
				ast.Inspect(decl, func(node ast.Node) bool {
					var rule string
					var at token.Pos
					switch node := node.(type) {
					case *ast.Ident:
						rule, at = openerRule(pkg.TypesInfo, node), node.Pos()
						if rule == "" && !direct[node] && sessionLockName(pkg.TypesInfo, node) {
							rule = "R3"
						}
					case *ast.SelectorExpr:
						rule, at = checkedRule(pkg.TypesInfo, node, tx, typed), node.Pos()
					case *ast.CallExpr:
						rule, at = sessionLockRule(pkg.TypesInfo, node, tx), node.Pos()
					}
					if rule == "" {
						return true
					}
					key := allowanceKey{pkg: within, function: function, rule: rule}
					calls[key] = append(calls[key], fmt.Sprintf("%s:%d %s in %s.%s", path,
						pkg.Fset.Position(at).Line, rule, pkg.Name, function))
					return true
				})
				key := allowanceKey{pkg: within, function: function, rule: "R4"}
				for _, at := range mixedContexts(pkg.TypesInfo, decl, named) {
					calls[key] = append(calls[key], fmt.Sprintf("%s:%d R4 in %s.%s", path,
						pkg.Fset.Position(at).Line, pkg.Name, function))
				}
			}
		}
	}
	allowed := map[allowanceKey]bool{}
	for _, entry := range allowances {
		key := allowanceKey{pkg: entry.pkg, function: entry.function, rule: entry.rule}
		allowed[key] = true
		if found := len(calls[key]); found != entry.count {
			lines = append(lines, fmt.Sprintf("allowance %s.%s %s: allowed %d, found %d",
				filepath.Base(entry.pkg), entry.function, entry.rule, entry.count, found))
			lines = append(lines, calls[key]...)
		}
	}
	for key, sites := range calls {
		if !allowed[key] {
			lines = append(lines, sites...)
		}
	}
	slices.Sort(lines)
	return lines, nil
}

type allowanceKey struct {
	pkg, function, rule string
}

func pgxTx(loaded []*packages.Package) (*types.Interface, error) {
	for _, pkg := range loaded {
		for _, imported := range pkg.Types.Imports() {
			if imported.Path() != pgxPath {
				continue
			}
			if tx, ok := imported.Scope().Lookup("Tx").Type().Underlying().(*types.Interface); ok {
				return tx, nil
			}
		}
	}
	return nil, errors.New("no loaded package imports pgx, so the guard cannot tell a transaction from a pool")
}

func typedTx(loaded []*packages.Package) (*types.Interface, error) {
	for _, pkg := range loaded {
		if obj := pkg.Types.Scope().Lookup("Tx"); pkg.PkgPath == typedPath && obj != nil {
			if tx, ok := obj.Type().Underlying().(*types.Interface); ok {
				return tx, nil
			}
		}
	}
	return nil, errors.New("platform/pg's Tx is not loaded, so the guard cannot tell a typed transaction from a pool")
}

func mixedContexts(info *types.Info, decl ast.Decl, named map[*types.Func]bool) []token.Pos {
	var found []token.Pos
	if function, ok := decl.(*ast.FuncDecl); ok && function.Body != nil {
		if object, ok := info.Defs[function.Name].(*types.Func); ok && named[object] {
			found = append(found, bodyMixes(info, function.Type, function.Body)...)
		}
	}
	ast.Inspect(decl, func(node ast.Node) bool {
		if lit, ok := node.(*ast.FuncLit); ok && isBodyType(info.TypeOf(lit)) {
			found = append(found, bodyMixes(info, lit.Type, lit.Body)...)
		}
		return true
	})
	return found
}

func bodyMixes(info *types.Info, signature *ast.FuncType, body *ast.BlockStmt) []token.Pos {
	var found []token.Pos
	contexts := newBodyContexts(info, signature, body)
	hooks := map[*ast.FuncLit]bool{}
	ast.Inspect(body, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.FuncLit:
			return !hooks[node] && !isBodyType(info.TypeOf(node))
		case *ast.CallExpr:
			if len(node.Args) > 0 && takesContextFirst(info, node) && !contexts.admits(node.Args[0]) {
				found = append(found, node.Args[0].Pos())
			}
			if calledFunction(info, node) == onCommit {
				for _, arg := range node.Args {
					if lit, ok := ast.Unparen(arg).(*ast.FuncLit); ok {
						hooks[lit] = true
					}
				}
			}
		}
		return true
	})
	return found
}

const onCommit = modulePath + "/internal/platform/pg.OnCommit"

func calledFunction(info *types.Info, call *ast.CallExpr) string {
	var name *ast.Ident
	switch fun := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		name = fun
	case *ast.SelectorExpr:
		name = fun.Sel
	default:
		return ""
	}
	if function, ok := info.Uses[name].(*types.Func); ok {
		return function.FullName()
	}
	return ""
}

func namedBodies(loaded []*packages.Package) map[*types.Func]bool {
	named := map[*types.Func]bool{}
	for _, pkg := range loaded {
		for _, file := range pkg.Syntax {
			called := map[*ast.Ident]bool{}
			ast.Inspect(file, func(node ast.Node) bool {
				switch node := node.(type) {
				case *ast.CallExpr:
					switch fun := ast.Unparen(node.Fun).(type) {
					case *ast.Ident:
						called[fun] = true
					case *ast.SelectorExpr:
						called[fun.Sel] = true
					}
				case *ast.Ident:
					function, ok := pkg.TypesInfo.Uses[node].(*types.Func)
					if ok && !called[node] && isBodyType(function.Type()) {
						named[function] = true
					}
				}
				return true
			})
		}
	}
	return named
}

func isBodyType(t types.Type) bool {
	signature, ok := t.(*types.Signature)
	if !ok || signature.Params().Len() != 2 || signature.Results().Len() == 0 {
		return false
	}
	results := signature.Results()
	second := signature.Params().At(1).Type().String()
	return signature.Params().At(0).Type().String() == "context.Context" &&
		(second == pgxPath+".Tx" || second == typedPath+".Tx") &&
		results.At(results.Len()-1).Type().String() == "error"
}

func takesContextFirst(info *types.Info, call *ast.CallExpr) bool {
	signature, ok := info.TypeOf(call.Fun).(*types.Signature)
	return ok && signature.Params().Len() > 0 && signature.Params().At(0).Type().String() == "context.Context"
}

var contextDerivations = []string{
	modulePath + "/internal/intake.OpenSettlers",
	modulePath + "/internal/intake.withRecording",
}

type bodyContexts struct {
	info     *types.Info
	from, to token.Pos
	param    *types.Var
	values   map[*types.Var][]ast.Expr
	decided  map[*types.Var]bool
}

func newBodyContexts(info *types.Info, signature *ast.FuncType, body *ast.BlockStmt) *bodyContexts {
	b := &bodyContexts{info: info, from: signature.Pos(), to: body.End(), values: map[*types.Var][]ast.Expr{}, decided: map[*types.Var]bool{}}
	if params := signature.Params.List; len(params) > 0 && len(params[0].Names) > 0 {
		if param, ok := info.Defs[params[0].Names[0]].(*types.Var); ok && param.Type().String() == "context.Context" {
			b.param = param
		}
	}
	ast.Inspect(body, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.AssignStmt:
			b.record(node.Lhs, node.Rhs)
		case *ast.ValueSpec:
			names := make([]ast.Expr, len(node.Names))
			for i, name := range node.Names {
				names[i] = name
			}
			b.record(names, node.Values)
		}
		return true
	})
	return b
}

func (b *bodyContexts) record(lhs, rhs []ast.Expr) {
	for i, target := range lhs {
		ident, ok := target.(*ast.Ident)
		if !ok {
			continue
		}
		object := b.info.Defs[ident]
		if object == nil {
			object = b.info.Uses[ident]
		}
		variable, ok := object.(*types.Var)
		if !ok {
			continue
		}
		var value ast.Expr
		switch {
		case len(rhs) == len(lhs):
			value = rhs[i]
		case len(rhs) == 1 && i == 0:
			value = rhs[0]
		}
		b.values[variable] = append(b.values[variable], value)
	}
}

func (b *bodyContexts) admits(expr ast.Expr) bool {
	switch expr := expr.(type) {
	case *ast.ParenExpr:
		return b.admits(expr.X)
	case *ast.Ident:
		variable, ok := b.info.Uses[expr].(*types.Var)
		if !ok || (variable != b.param && (variable.Pos() < b.from || variable.Pos() >= b.to)) {
			return false
		}
		return b.admitsVariable(variable)
	case *ast.CallExpr:
		return len(expr.Args) > 0 && b.derives(expr) && b.admits(expr.Args[0])
	}
	return false
}

func (b *bodyContexts) admitsVariable(variable *types.Var) bool {
	if decided, ok := b.decided[variable]; ok {
		return decided
	}
	b.decided[variable] = true
	values := b.values[variable]
	admitted := variable == b.param || len(values) > 0
	for _, value := range values {
		if value == nil || !b.admits(value) {
			admitted = false
		}
	}
	b.decided[variable] = admitted
	return admitted
}

func (b *bodyContexts) derives(call *ast.CallExpr) bool {
	var name *ast.Ident
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		name = fun
	case *ast.SelectorExpr:
		name = fun.Sel
	default:
		return false
	}
	function, ok := b.info.Uses[name].(*types.Func)
	return ok && slices.Contains(contextDerivations, function.FullName())
}

func openerRule(info *types.Info, ident *ast.Ident) string {
	function, ok := info.Uses[ident].(*types.Func)
	if ok && function.Pkg() != nil && function.Pkg().Path() == pgxPath && slices.Contains(transactionOpeners, function.Name()) {
		return "R1"
	}
	return ""
}

func checkedRule(info *types.Info, selector *ast.SelectorExpr, inside ...*types.Interface) string {
	selection := info.Selections[selector]
	if selection == nil {
		return ""
	}
	if selection.Kind() != types.MethodVal && selection.Kind() != types.MethodExpr {
		return ""
	}
	method, ok := selection.Obj().(*types.Func)
	if !ok {
		return ""
	}
	params := method.Type().(*types.Signature).Params()
	if params.Len() == 0 || params.At(0).Type().String() != "context.Context" {
		return ""
	}
	receiver := method.Type().(*types.Signature).Recv().Type()
	for _, tx := range inside {
		if !ownsMethod(tx, method.Name()) {
			continue
		}
		if types.Implements(receiver, tx) || types.Implements(types.NewPointer(receiver), tx) {
			return ""
		}
	}
	switch name := method.Name(); {
	case slices.Contains(connectionTakers, name):
		return "R2"
	case slices.Contains(statementRunners, name):
		return "R3"
	}
	return ""
}

func ownsMethod(tx *types.Interface, name string) bool {
	for i := range tx.NumMethods() {
		if tx.Method(i).Name() == name {
			return true
		}
	}
	return false
}

func directCallNames(decl ast.Decl) map[*ast.Ident]bool {
	direct := make(map[*ast.Ident]bool)
	ast.Inspect(decl, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch fun := ast.Unparen(call.Fun).(type) {
		case *ast.Ident:
			direct[fun] = true
		case *ast.SelectorExpr:
			direct[fun.Sel] = true
		}
		return true
	})
	return direct
}

func sessionLockName(info *types.Info, ident *ast.Ident) bool {
	function, ok := info.Uses[ident].(*types.Func)
	if !ok {
		return false
	}
	name := function.FullName()
	return name == modulePath+"/internal/platform/pg.TryLock" || name == modulePath+"/internal/platform/pg.Unlock"
}

func sessionLockRule(info *types.Info, call *ast.CallExpr, tx *types.Interface) string {
	name := calledFunction(info, call)
	if name != modulePath+"/internal/platform/pg.TryLock" && name != modulePath+"/internal/platform/pg.Unlock" {
		return ""
	}
	if len(call.Args) < 2 {
		return "R3"
	}
	receiver := info.TypeOf(call.Args[1])
	if receiver != nil && (types.Implements(receiver, tx) || types.Implements(types.NewPointer(receiver), tx)) {
		return ""
	}
	return "R3"
}

func declName(decl ast.Decl) string {
	function, ok := decl.(*ast.FuncDecl)
	if !ok {
		return "init"
	}
	if function.Recv == nil || len(function.Recv.List) == 0 {
		return function.Name.Name
	}
	receiver := function.Recv.List[0].Type
	if index, ok := receiver.(*ast.IndexExpr); ok {
		receiver = index.X
	}
	if star, ok := receiver.(*ast.StarExpr); ok {
		if ident, ok := star.X.(*ast.Ident); ok {
			return "(*" + ident.Name + ")." + function.Name.Name
		}
	}
	if ident, ok := receiver.(*ast.Ident); ok {
		return "(" + ident.Name + ")." + function.Name.Name
	}
	return function.Name.Name
}

func relativePath(dir, file string) string {
	if rel, err := filepath.Rel(dir, file); err == nil {
		return filepath.ToSlash(rel)
	}
	return file
}

func moduleDir(t *testing.T) string {
	t.Helper()
	return testcheckout.In(t, filepath.Join("..", ".."))
}

func TestNoTransactionOrStatementBypassesTheBoundary(t *testing.T) {
	lines, err := boundaryLines(t, moduleDir(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) > 0 {
		t.Fatalf("the guard listed calls outside the transaction boundary:\n  %s", strings.Join(lines, "\n  "))
	}
}
