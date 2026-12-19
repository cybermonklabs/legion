package textcheck

import (
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testcheckout"
	"golang.org/x/tools/go/packages"
)

// The transaction boundary of the daemon: every transaction, every connection taken from a pool
// and every statement on a pool or a connection goes through store.Transact or
// store.TransactWith, whatever its SQL. The guard type-checks every package of the module that
// the legion binary links and lists each call outside that boundary. It parses no SQL: a read
// outside a write's transaction runs in a read-only TransactWith, where PostgreSQL itself refuses
// every write to a table or a sequence (store's TestAReadOnlyTransactionRefusesEveryWrite).

const (
	modulePath = "github.com/sjawhar/legion/daemon"
	pgxPath    = "github.com/jackc/pgx/v5"
	typedPath  = modulePath + "/internal/platform/pg"
)

// transactionOpeners are the functions of pgx that open a transaction by hand (R1), named through
// the package or through a dot import.
var transactionOpeners = []string{"BeginFunc", "BeginTxFunc"}

// connectionTakers are the methods that open a transaction or take a connection (R2), database/sql's
// included.
var connectionTakers = []string{"Begin", "BeginTx", "BeginRaw", "Acquire", "AcquireFunc", "Conn"}

// statementRunners are the methods that run a statement (R3), a read included, database/sql's
// included, and pgconn's pipeline, which sends statements with no further context.
var statementRunners = []string{"Exec", "ExecParams", "ExecPrepared", "ExecBatch", "SendBatch", "CopyFrom", "CopyTo",
	"Prepare", "Deallocate", "DeallocateAll", "Query", "QueryRow", "QueryFunc",
	"QueryText", "QueryRowText", "ExecText", "ExecContext", "QueryContext", "QueryRowContext", "PrepareContext",
	"StartPipeline"}

// allowance is one function's calls the guard admits, by rule, with their exact count.
type allowance struct {
	pkg, function, rule string
	count               int
}

// allowances is every call outside the boundary the guard admits. Each entry's count is exact: a
// second such call, a missing one, and a call in a function of the same name in another package
// all fail the guard.
var allowances = []allowance{
	// The Postgres layer is the boundary. Its one acquire feeds transactions, cursors and the pooled
	// session form (pg.Session); its text methods send their callers' statements.
	{"internal/platform/pg", "TransactRaw", "R2", 1},
	// A transaction begins on a connection the pool's one hand-out gave (beginOn): a read-only one
	// with BEGIN, a write with its opening batch. The epoch take is one transaction of class boot,
	// on a connection of its own, outside the gate it takes.
	{"internal/platform/pg", "(*Pool).beginOn", "R2", 1},
	{"internal/platform/pg", "(*Pool).beginOn", "R3", 1},
	{"internal/platform/pg", "(*Pool).TakeEpoch", "R2", 2},
	// Pool.Write and Pool.Read open the typed transaction through TransactRaw, which begins on the
	// pool through this adapter.
	{"internal/platform/pg", "(begins).BeginTx", "R2", 1},
	{"internal/platform/pg", "(*Pool).acquire", "R2", 1},
	{"internal/platform/pg", "(*Pool).rawText", "R2", 1},
	{"internal/platform/pg", "(*Pool).QueryText", "R3", 1},
	{"internal/platform/pg", "(*Pool).QueryRowText", "R3", 1},
	{"internal/platform/pg", "(*Pool).ExecText", "R3", 1},
	{"internal/platform/pg", "(*Pool).Ping", "R2", 1},
	// A dialled connection (pg.Dial) and the session store's (pg.SessionStoreConn) begin on their own
	// connection, which no pool holds; a dialled connection also sends the one statement PostgreSQL
	// runs only outside a transaction (store's concurrently, below).
	{"internal/platform/pg", "(*Conn).BeginTx", "R2", 1},
	{"internal/platform/pg", "(*Conn).Exec", "R3", 1},
	{"internal/platform/pg", "(*SessionStoreConn).BeginTx", "R2", 1},
	// A pooled session's transaction begins on the session's connection, once, through beginOn's
	// opening batch; each later begin is an outcome read of a commit whose reply was lost, on the
	// pool.
	{"internal/platform/pg", "(*sessionBegin).BeginTx", "R2", 1},
	{"internal/store", "(*Pool).BeginTx", "R2", 1},
	{"internal/store", "(*Pool).Query", "R3", 1},
	{"internal/store", "(*Pool).QueryRow", "R3", 1},
	{"internal/store", "(*Pool).Exec", "R3", 1},
	// A migration commits with its schema_version row on its session's connection. A lost reply
	// fails the boot, and the next boot reads the row (versionRecorded) and applies nothing twice.
	// The migration registers no hook.
	{"internal/platform/pg", "(*Session).Migrate", "R1", 1},
	{"internal/platform/pg", "(*Pool).applyMigration", "R3", 2},
	{"internal/platform/pg", "widenSchemaVersion", "R3", 2},
	{"internal/platform/pg", "versionRecorded", "R3", 1},
	{"internal/platform/pg", "SchemaVersionExists", "R3", 1},
	// The session-lock operations send through a pinned connection or a transaction; a session's
	// end frees its locks, then runs DISCARD ALL and pgx's DeallocateAll on a migration's connection
	// before it goes back.
	{"internal/platform/pg", "TryLock", "R3", 1},
	{"internal/platform/pg", "Unlock", "R3", 1},
	{"internal/platform/pg", "(*Session).TryLock", "R3", 1},
	{"internal/platform/pg", "(*Session).Unlock", "R3", 1},
	{"internal/platform/pg", "(*Session).end", "R3", 3},
	// The build of an index of claims while the daemon serves (store.Store.BuildClaimIndexes): its
	// one send of a create index concurrently or a drop index concurrently, which PostgreSQL runs
	// only outside a transaction, on the build's own connection. Its other statements run in
	// read-only TransactWiths on that connection.
	{"internal/store", "concurrently", "R3", 1},
}

// excludedPackages are the packages the guard does not walk, each with its reason.
var excludedPackages = map[string]string{
	// The session database is one connection that the CLI and the launcher hold
	// (pg.SessionStoreConn), with no second connection on which Transact could read a lost commit's
	// outcome. The client runs a transaction again only on a server connection it could not repair
	// and only before it sent COMMIT, where nothing of the transaction can have committed, and on a
	// lost COMMIT it closes the connection and returns the error, running nothing again: the
	// launcher's keeper reads that error as a save that may have landed, which a later refusal that
	// the row moved to it adopts, and an import run again answers Identical.
	"internal/ompsessions": "one connection, and no second one to read an outcome on",
}

// boundaryGuard is the transaction-boundary guard over the module at dir.
type boundaryGuard struct {
	dir string
	// expected lists the module's packages that the binary links: `go list -deps ./cmd/legion`,
	// run in dir, kept to the module's own import paths. It is read first, and on its own.
	expected func() ([]string, error)
	// load is packages.Load. TestTheBoundaryGuardRefusesALoadOfNoPackage gives it a loader that
	// answers no package and no error.
	load func(cfg *packages.Config, patterns ...string) ([]*packages.Package, error)
}

// newBoundaryGuard is the guard over dir, with the go list above and packages.Load.
func newBoundaryGuard(dir string) *boundaryGuard {
	return &boundaryGuard{
		dir: dir,
		expected: func() ([]string, error) {
			list := exec.Command("go", "list", "-deps", "-f", "{{.ImportPath}}", "./cmd/legion")
			list.Dir = dir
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
		},
		load: packages.Load,
	}
}

// run reads expected, then loads exactly those patterns with overlay, then compares the two. It
// returns the guard's result lines, or an error that starts with UNKNOWN when expected is empty or
// the load falls short of it. It returns that error before it walks any call.
func (g *boundaryGuard) run(overlay map[string][]byte) ([]string, error) {
	expected, err := g.expected()
	if err != nil {
		return nil, fmt.Errorf("UNKNOWN: %w", err)
	}
	if len(expected) == 0 {
		return nil, errors.New("UNKNOWN: go list named no package of the module")
	}
	cfg := &packages.Config{
		Mode:    packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo,
		Dir:     g.dir,
		Overlay: overlay,
	}
	loaded, err := g.load(cfg, expected...)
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
			path := relativePath(g.dir, pkg.Fset.Position(file.Pos()).Filename)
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

// allowanceKey is a checked call's package within the module, function and rule.
type allowanceKey struct {
	pkg, function, rule string
}

// pgxTx is pgx's Tx interface, read from the type information of a loaded package that imports
// pgx.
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

// typedTx is platform/pg's Tx, the typed transaction: each statement it sends is inside the
// boundary, as one a pgx.Tx sends is.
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

// mixedContexts is every call inside a transaction body whose context argument is not the body's
// own context (R4): a variable declared outside the body, a local that holds one, or any other
// expression, such as r.Context() (bodyContexts). Such a call runs outside the commit scope, so a
// hook it registers panics, a wake it sends comes before the commit, and a transaction it opens is
// its own. A body is every function literal of a transaction body's type (isBodyType), whatever
// function it is passed to: store.Transact, store.ReadOnly, a wrapper such as serializedTx, or a
// variable; and decl itself when it declares a function the module names where a body goes
// (namedBodies), such as store.ReadOnly(ctx, pool, "read claims", readClaims).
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

// bodyMixes is every call of one transaction body, given by its signature and its statements,
// whose context argument the body's bodyContexts does not admit. A function literal nested in the
// body runs before the commit — a deferred literal, a literal called at once, a callback a
// synchronous call runs — so its calls are checked with the body's contexts. Two are skipped: a
// literal that is itself a body, which is checked as one, and a hook given to pg.OnCommit,
// which runs once the commit is over.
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

// onCommit is the hook registration function, whose hook runs after the commit.
const onCommit = modulePath + "/internal/platform/pg.OnCommit"

// calledFunction is the full name of the function or method call names, "" for a call of a
// function value.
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

// namedBodies is every function or method of a transaction body's type that the loaded code names
// as a value rather than calling it: a named function given where a body goes, as
// store.ReadOnly(ctx, pool, "read claims", readClaims) gives readClaims.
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

// isBodyType reports whether t is a transaction body's type: it takes (context.Context, pgx.Tx)
// or (context.Context, pg.Tx) and its last result is an error. That is the body
// store.TransactWith runs, func(context.Context, pgx.Tx) error, the one store.ReadOnly runs,
// func(context.Context, pgx.Tx) (T, error), and the typed one pg.Pool.Write and Read run.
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

// takesContextFirst reports whether call's callee takes a context.Context first.
func takesContextFirst(info *types.Info, call *ast.CallExpr) bool {
	signature, ok := info.TypeOf(call.Fun).(*types.Signature)
	return ok && signature.Params().Len() > 0 && signature.Params().At(0).Type().String() == "context.Context"
}

// contextDerivations are the functions the daemon's transaction bodies derive a context with, each
// named by its one kind of caller: intake.OpenSettlers, the run settlers that ApplyFact, the
// reconcile (reconcileListing) and the outbox's settling bodies open on their own context;
// intake.beforeNextFact, which ApplyFact's body uses for the hooks that run before the next fact;
// and intake.withRecording, which ApplyFact's body uses to carry the fact's recording to its
// handlers (intake.NoteRecorded). Each takes a context first and answers, as its first result, that
// context with its hooks or its value added, so the context it answers is still in the body's
// commit scope. A derivation no body uses is not admitted: the body that first needs one names it
// here.
var contextDerivations = []string{
	modulePath + "/internal/intake.OpenSettlers",
	modulePath + "/internal/intake.beforeNextFact",
	modulePath + "/internal/intake.withRecording",
}

// bodyContexts is what R4 admits as a context argument in one transaction body: the body's own
// context parameter; a call of a contextDerivations function on an admitted context; and a
// variable the body declares, or its own parameter, each value of which the body gives it is an
// admitted context. A local whose value is anything else — another context, r.Context(), a
// derivation of either — is not admitted, wherever it is declared.
type bodyContexts struct {
	info *types.Info
	// from and to bound the body, its signature included: a variable declared between them is the
	// body's own.
	from, to token.Pos
	param    *types.Var
	// values is each value the body gives a variable, in its body or in a function literal inside
	// it, nil for a value the guard cannot read: a result of a call other than the first, or a
	// declaration with no value.
	values  map[*types.Var][]ast.Expr
	decided map[*types.Var]bool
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

// record keeps the value each of lhs is given by rhs: one value each, or the first result of the
// one call rhs holds for lhs's first, and nil for the rest.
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

// admits reports whether expr is an admitted context of the body.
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

// admitsVariable reports whether every value the body gives variable is an admitted context, and
// that it is the body's parameter or is given one. A variable met again while it is decided is
// taken as admitted there: its other values decide it.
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

// derives reports whether call calls one of contextDerivations.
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

// openerRule is R1 for an identifier that names a pgx function that opens a transaction by hand,
// called or not, whether the identifier is the selector of `pgx.BeginFunc` or stands alone under a
// dot import of pgx, and "" for any other.
func openerRule(info *types.Info, ident *ast.Ident) string {
	function, ok := info.Uses[ident].(*types.Func)
	if ok && function.Pkg() != nil && function.Pkg().Path() == pgxPath && slices.Contains(transactionOpeners, function.Name()) {
		return "R1"
	}
	return ""
}

// checkedRule is the rule a selector breaks, or "" for one the guard does not check: a method of
// the checked surface whose declaring type implements none of inside, pgx.Tx and pg.Tx (R2, R3),
// called, taken as a method value, or named in a method expression. A method of the surface is one
// of the names above whose signature takes a context.Context first, whatever the caller passes
// there. The guard judges the type that declares the selected method, not the outer receiver, and
// admits only that interface's own methods: a type that embeds pg.Tx and *pg.Pool implements pg.Tx
// and still sends the pool's statements outside every transaction, and so does a type whose
// depth-1 field promotes a method of pg.Tx's name in place of a depth-2 pg.Tx's. A method of an
// interface is checked as one of a pool, since the guard cannot see what the interface holds.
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

// ownsMethod reports whether name is one of tx's own methods.
func ownsMethod(tx *types.Interface, name string) bool {
	for i := range tx.NumMethods() {
		if tx.Method(i).Name() == name {
			return true
		}
	}
	return false
}

// directCallNames distinguishes a direct function call, whose arguments are
// checked, from taking the lock function as a value, whose eventual receiver is unknown.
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

// sessionLockRule treats a registry session-lock call as a send on its connection argument.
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

// declName is a declaration's name as the guard reports it: a function's name, a method's
// receiver and name ((*Pool).BeginTx), or "init" for a declaration outside any function.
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

// relativePath is file relative to dir, with forward slashes.
func relativePath(dir, file string) string {
	if rel, err := filepath.Rel(dir, file); err == nil {
		return filepath.ToSlash(rel)
	}
	return file
}

// moduleDir is the module this test belongs to, two directories above it (the checkout's copy
// under Bazel, where runfiles are links and go refuses to embed an irregular file).
func moduleDir(t *testing.T) string {
	t.Helper()
	return testcheckout.In(t, filepath.Join("..", ".."))
}

// plantedFile is one file of package daemon that no build sees, kept in testdata/planted, which
// the guard loads in an overlay as if it were in internal/daemon; and the function each of its
// marked lines is in. Each line marked "reported" must be listed with its rule, and nothing else
// of it.
type plantedFile struct {
	name     string
	function func(mark string) string
}

// plantedDir holds the planted sources, relative to the module. go build, go vet and Gazelle skip
// a testdata directory, so no build sees them but this test's overlay.
var plantedDir = filepath.Join("internal", "textcheck", "testdata", "planted")

var plantedFiles = []plantedFile{
	// Calls outside the boundary of every receiver kind, and the forms inside it.
	{"planted_transaction.go", func(mark string) string {
		if mark == "L9" {
			return "apply"
		}
		return "plantedOwner"
	}},
	// pgx imported into the file's own scope, so its opener is named with no selector.
	{"planted_dot_transaction.go", func(string) string { return "plantedDotOwner" }},
	// Transaction bodies, one passed straight to store.Transact, one a wrapper runs, one
	// store.ReadOnly runs and one a named function given where a body goes, that pass contexts from
	// outside the body to calls inside it and inside literals nested in it (R4), beside the forms R4
	// admits.
	{"planted_context_transaction.go", func(mark string) string {
		if mark == "L23" {
			return "plantedNamedBody"
		}
		return "plantedMixed"
	}},
}

// plantedMark is a planted line's mark: its name and the rule it must be reported under.
var plantedMark = regexp.MustCompile(`// (L[0-9]+) reported: (R[0-9])`)

// TestNoTransactionOrStatementBypassesTheBoundary runs the guard over the module with the planted
// files added. The production code must add no line; the planted files must add exactly their
// forty marked lines. A real call outside the boundary fails by being listed, a guard blind to a
// receiver kind, a method, a method value, a method expression, a context of another type,
// database/sql, a dot import, pgconn's pipeline, a context from outside a transaction's body, a
// local that holds one, a body a wrapper runs, a body that returns a value, a typed body, a literal
// nested in a body, a named function given where a body goes, or a package fails by a missing
// marked line. So does a guard blind to a planted pool or raw-SQL method on a type that also
// implements pg.Tx or pgx.Tx: one promoted beside the interface (plantedTypedAndPool,
// plantedRawAndPool), one declared by an interface that embeds pg.Tx, and one a depth-1 field
// promotes in place of the interface's own (the plantedShadow types). A guard that reaches into the
// boundary fails by listing the TransactWith body, the savepoint, the statement in a transaction, a
// typed statement (on pg.Tx, or promoted from depth 2), a context the body derived, a nested body's
// own context, a nested literal that passes the body's own context or a hook.
func TestNoTransactionOrStatementBypassesTheBoundary(t *testing.T) {
	dir := moduleDir(t)
	overlay := map[string][]byte{}
	var want []string
	for _, file := range plantedFiles {
		planted := filepath.Join(dir, "internal", "daemon", file.name)
		if _, err := os.Stat(planted); err == nil {
			t.Fatalf("%s exists on disk; the planted file is an overlay only", planted)
		}
		source, err := os.ReadFile(filepath.Join(dir, plantedDir, file.name))
		if err != nil {
			t.Fatalf("UNKNOWN: the planted source %s cannot be read: %v", file.name, err)
		}
		overlay[planted] = source
		for number, line := range strings.Split(string(source), "\n") {
			mark := plantedMark.FindStringSubmatch(line)
			if mark == nil {
				continue
			}
			want = append(want, "internal/daemon/"+file.name+":"+strconv.Itoa(number+1)+" "+mark[2]+" in daemon."+file.function(mark[1]))
		}
	}
	if len(want) != 40 {
		t.Fatalf("the planted files mark %d lines, want 40", len(want))
	}
	slices.Sort(want)

	start := time.Now()
	lines, err := newBoundaryGuard(dir).run(overlay)
	t.Logf("the guard ran in %s", time.Since(start).Round(time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) == 0 {
		t.Fatal("the guard listed no call, not even the planted ones: it reads nothing")
	}
	if !slices.Equal(lines, want) {
		t.Fatalf("the guard listed:\n  %s\nwant exactly the planted lines:\n  %s", strings.Join(lines, "\n  "), strings.Join(want, "\n  "))
	}
	t.Logf("the guard listed:\n  %s", strings.Join(lines, "\n  "))
}

// A guard that loaded nothing has not passed: given a loader that answers no package and no
// error, it refuses with UNKNOWN before it compares anything.
func TestTheBoundaryGuardRefusesALoadOfNoPackage(t *testing.T) {
	g := newBoundaryGuard(moduleDir(t))
	g.load = func(*packages.Config, ...string) ([]*packages.Package, error) { return nil, nil }
	expected, err := g.expected()
	if err != nil {
		t.Fatal(err)
	}
	if len(expected) <= 1 {
		t.Fatalf("go list named %d packages of the module, want more than one", len(expected))
	}
	lines, err := g.run(nil)
	if lines != nil {
		t.Fatalf("the guard over no package listed %v, want nil", lines)
	}
	if want := fmt.Sprintf("UNKNOWN: loaded 0 of %d packages, 0 with errors", len(expected)); err == nil || err.Error() != want {
		t.Fatalf("the guard over no package = %v, want %q", err, want)
	}
}
