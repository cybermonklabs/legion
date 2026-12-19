//go:build !race

// The guard is static: it reads the module's source, so the race detector adds nothing to it,
// and leaving it out of the -race run spares that job building every dependency's export data a
// second time.

package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

// lockEffect is a lock a function's own statements, or the functions it calls, take in the
// transaction they run in: a project's copy lock (docs.lockProjectCopies), a
// doc_settlements_pending row, or the event owner's row an event append locks.
type lockEffect uint8

const (
	takesCopyLock lockEffect = 1 << iota
	takesPendingRow
	appendsEvent
)

var (
	pendingRowWrite = regexp.MustCompile(`\b(?:insert into|delete from|update) doc_settlements_pending\b`)
	eventInsert     = regexp.MustCompile(`\binsert into events\b`)
)

// ownTransactionFunctions are the functions that run in a transaction of their own, never their
// caller's, and commit it before they return (see TestCopyLockComesBeforeEveryPendingRowAndEvent):
// each settlement settleOwedNow runs opens and commits its own, and SettleIssueDocuments, which
// settleIssueBeforeClose calls, refuses a joined context; sweepClosedIssueAsks begins and commits
// its own; writeIssue, the PATCH's write core, runs each attempt (writeIssueAttempt) in a
// transaction the attempt begins and commits or rolls back, so what one attempt or one call takes
// does not order the next attempt or its caller's later calls; the pass of R25's boot fix under
// its lease (parentStatusFixPass.run) holds no transaction and no ledger across its steps: its
// planning transaction rolls back before the first step, each step commits its own in writeIssue,
// and its record is a statement of its own, so the pass holds nothing when it returns and a later
// try of the lease is not ordered after it; and the two boot one-shots that main runs before that fix
// (api.RunParentStatusFixAtBoot) and that take a pending row or append an event hold nothing when
// they return, so main holds neither when the fix runs: restoreDecidedWordings runs
// docs.Service.RestoreDecidedWordings, which begins one transaction and commits it or rolls it
// back before it returns; and repairIssueAsks runs api.RepairIssueAsks, which repairs each issue
// in a transaction of its own (repairIssueAsksOf) that its ledger commits or its deferred rollback
// ends.
var ownTransactionFunctions = []string{
	"docs.Service.settleOwedNow",
	"api.server.settleIssueBeforeClose",
	"api.server.sweepClosedIssueAsks",
	"api.server.writeIssueAttempt",
	"api.server.writeIssue",
	"api.parentStatusFixPass.run",
	"main.restoreDecidedWordings",
	"main.repairIssueAsks",
}

// afterFuncPackages are the packages whose AfterFunc runs the function it is passed on a goroutine
// of its own, never at the call (see TestCopyLockComesBeforeEveryPendingRowAndEvent): the standard
// library's time, this module's clock (the Clock interface, and the real clock, whose AfterFunc is
// time.AfterFunc) and clocktest (the fake, which starts the function on a goroutine of its own when
// a move reaches its moment, or as it is armed for a moment already reached).
var afterFuncPackages = []string{
	"time",
	"github.com/sjawhar/envoy/internal/clock",
	"github.com/sjawhar/envoy/internal/clock/clocktest",
}

// TestCopyLockComesBeforeEveryPendingRowAndEvent enforces the order the copy lock's deadlock
// freedom rests on (docs.lockProjectCopies): no transaction takes a project's copy lock after it
// has written a doc_settlements_pending row or appended an event. A holder of the copy lock goes
// on to take other documents' pending rows and to append events, each of which locks its event
// owner's row (events.Broker.Append), so a transaction waiting on the copy lock while holding a
// pending row, or an owner row an append of its own took, could close a cycle with it.
//
// It type-checks the Dispatch server's packages of this module from source, the packages they
// import from their export data (go list -export), and finds each lock from the SQL that takes
// it, read as TestNoForUpdateOnOwnerTables reads statements: the copy lock from
// docs.projectCopiesLock, a pending row from an insert into, update of or delete from
// doc_settlements_pending, and an event append from an insert into events. A function takes a
// lock when its own statements do or a function it calls takes it. Each function body, a function
// literal's included, is then read in statement order, and a call that takes the copy lock is
// refused when a call before it, on some path that reaches it, took a pending row or appended an
// event.
//
// A call reaches what the type checker says it names: a function or method, every method of this
// module's types that implements an interface method it calls (s.deps.Docs.SettleCopiesOf reaches
// docs.Service's), and, for a call through a variable or a struct field (transition.Apply,
// options.WriteBlock), every function this module stores in that variable or field. A function
// passed as an argument runs at the call, except to the AfterFunc of a package afterFuncPackages
// lists (time.AfterFunc, clock.Clock's and clocktest.Fake's) or a Go method, which run it on a
// goroutine of its own and so in a transaction of its own; go statements are skipped for the
// same reason, and deferred calls count toward what a function takes but not toward its order. A
// branch that ends in a return or a panic carries nothing past its if.
//
// It orders calls, not statements. What a statement takes is read from its SQL into the function
// whose body holds it, and ordered only where that function is called: in that body itself, the
// call that runs the statement (tx.Exec, QueryRow, the pool's methods) takes nothing as far as the
// check sees. So an inline statement that writes a pending row or appends an event before a call
// that takes the copy lock in the same body passes, and so does an inline copy lock after a call
// that took either; a statement is ordered only through a function of its own, as
// markSettlementPending, clearSettlementPending, lockProjectCopies and events.Broker.Append each
// run theirs. Nor does it tell transactions apart, so a function that commits one transaction and
// takes the copy lock in the next reads as one, except across a call of a function
// ownTransactionFunctions lists: that function runs in a transaction of its own and commits it, so
// what it takes does not order its caller's later calls. Its own body is checked as every other is,
// and a call of it that takes the copy lock is still refused after its caller took a pending row or
// appended an event, whose transaction can still be open while it waits. The guard fails when a
// listed name no longer names a function, so a rename cannot drop it from the list unseen.
// TestCopyLockOrderGuardFollowsTheLockTakers holds the resolution to the chains this rule is about,
// so the check cannot pass by losing them.
func TestCopyLockComesBeforeEveryPendingRowAndEvent(t *testing.T) {
	t.Parallel()
	graph := copyLockGraph(t)
	var offences []string
	for _, fn := range graph.functions {
		offences = append(offences, graph.orderOffences(fn)...)
	}
	slices.Sort(offences)
	offences = slices.Compact(offences)
	if len(offences) > 0 {
		t.Fatalf("the copy lock is taken after a pending row or an event append:\n\t%s\n"+
			"Take the copy lock (lockProjectCopies, through copiedAskSources, owedCopiesOf or "+
			"SettleCopiesOf) before any doc_settlements_pending row and any event append: its holder "+
			"goes on to take both, so a transaction waiting on it while holding either can deadlock.",
			strings.Join(offences, "\n\t"))
	}
}

// TestCopyLockOrderGuardFollowsTheLockTakers holds the guard's resolution to the chains its rule
// is about: if a rename or a refactor hid one of these from it, the guard would pass by seeing
// nothing.
func TestCopyLockOrderGuardFollowsTheLockTakers(t *testing.T) {
	t.Parallel()
	graph := copyLockGraph(t)
	for _, want := range []struct {
		function string
		effect   lockEffect
	}{
		{"docs.lockProjectCopies", takesCopyLock},
		{"docs.Service.SettleCopiesOf", takesCopyLock},
		{"docs.Service.reconcileAskBlocks", takesCopyLock},
		{"docs.Service.RestoreDecidedWordings", takesCopyLock | takesPendingRow},
		{"docs.Service.settleRoomWithin", takesCopyLock | takesPendingRow | appendsEvent},
		{"api.server.transitionAskTx", takesCopyLock | takesPendingRow},
		{"api.server.closeAskTx", takesCopyLock | takesPendingRow | appendsEvent},
		{"docs.PgVersioned.appendUpdateTxClass", takesPendingRow},
		{"docs.Ledger.Commit", takesPendingRow},
		{"api.server.appendEvent", appendsEvent},
		{"api.server.storeArtifact", takesPendingRow | appendsEvent},
		{"api.server.createIssue", takesPendingRow | appendsEvent},
	} {
		fn := graph.named[want.function]
		if fn == nil {
			t.Errorf("the guard finds no function %s", want.function)
			continue
		}
		if fn.reach&want.effect != want.effect {
			t.Errorf("the guard sees %s take %s, want %s", want.function, fn.reach, want.effect)
		}
	}
}

func (effect lockEffect) String() string {
	var names []string
	if effect&takesCopyLock != 0 {
		names = append(names, "the copy lock")
	}
	if effect&takesPendingRow != 0 {
		names = append(names, "a pending row")
	}
	if effect&appendsEvent != 0 {
		names = append(names, "an event append")
	}
	if len(names) == 0 {
		return "nothing"
	}
	return strings.Join(names, ", ")
}

// lockFunction is one function body the guard reads: a declared function or method, or a
// function literal.
type lockFunction struct {
	name   string
	pkg    string
	body   *ast.BlockStmt
	source moduleSource
	seeds  lockEffect
	reach  lockEffect
	// ownTransaction marks a function ownTransactionFunctions lists.
	ownTransaction bool
}

type lockGraph struct {
	root string
	info *types.Info
	// constants is the module's string constants (stringConstants), which a statement's SQL is
	// read through.
	constants map[string]string
	functions []*lockFunction
	named     map[string]*lockFunction
	// sources are the parsed files the graph was built from, which the route guards read every
	// route declaration off (keyedRouteHandlers).
	sources  []moduleSource
	declared map[*types.Func]*lockFunction
	literals map[*ast.FuncLit]*lockFunction
	// stored are the functions this module assigns to each variable or struct field, which a
	// call through it runs.
	stored map[*types.Var][]*lockFunction
	// fieldParams is each struct field written from a local variable, with those variables
	// (send: send in a constructor): where the variable is a parameter of a declared function, the
	// field stores what that function's callers hand it (addHanded).
	fieldParams map[*types.Var][]*types.Var
	// concrete are this module's named types that are not interfaces, the candidates for an
	// interface method call.
	concrete        []types.Type
	implementations map[*types.Func][]*lockFunction
}

// listedPackage is the part of `go list -json` the guards read. DepOnly marks a package go list
// read only as a dependency of the patterns it was given.
type listedPackage struct {
	ImportPath string
	Dir        string
	GoFiles    []string
	Export     string
	Module     *struct{ Main bool }
	DepOnly    bool
}

// moduleImporter type-checks this module's packages from source, recording their syntax and type
// information, and imports every other package from its export data.
type moduleImporter struct {
	fset     *token.FileSet
	listed   map[string]listedPackage
	exported types.Importer
	checked  map[string]*types.Package
	info     *types.Info
	sources  []moduleSource
	problems []error
}

func (m *moduleImporter) Import(path string) (*types.Package, error) {
	if pkg, ok := m.checked[path]; ok {
		return pkg, nil
	}
	listed, ok := m.listed[path]
	if !ok || listed.Module == nil || !listed.Module.Main {
		return m.exported.Import(path)
	}
	var files []*ast.File
	for _, name := range listed.GoFiles {
		file, err := parser.ParseFile(m.fset, filepath.Join(listed.Dir, name), nil, 0)
		if err != nil {
			return nil, err
		}
		files = append(files, file)
		m.sources = append(m.sources, moduleSource{path: filepath.Join(listed.Dir, name), file: file, positions: m.fset})
	}
	config := types.Config{Importer: m, Error: func(err error) { m.problems = append(m.problems, err) }}
	pkg, _ := config.Check(path, m.fset, files, m.info)
	m.checked[path] = pkg
	return pkg, nil
}

// sharedCopyLockGraph is the graph the guard's tests read, built once per test binary: building it
// runs go list and type-checks the Dispatch server. A failed build's error is kept and reported by
// each test that asks for the graph.
var sharedCopyLockGraph = sync.OnceValues(buildCopyLockGraph)

func copyLockGraph(t *testing.T) *lockGraph {
	t.Helper()
	graph, err := sharedCopyLockGraph()
	if err != nil {
		t.Fatal(err)
	}
	return graph
}

// buildCopyLockGraph reads the packages from its own go list and the files on disk, which
// `go test -overlay` does not reach: a mutation probe of the guard edits the file itself.
func buildCopyLockGraph() (*lockGraph, error) {
	root, modules, err := listModule(&types.Info{
		Defs:       map[*ast.Ident]types.Object{},
		Uses:       map[*ast.Ident]types.Object{},
		Selections: map[*ast.SelectorExpr]*types.Selection{},
	}, "./cmd/dispatch")
	if err != nil {
		return nil, err
	}
	if _, err := modules.Import("github.com/sjawhar/envoy/cmd/dispatch"); err != nil {
		return nil, fmt.Errorf("type-check the Dispatch server: %w", err)
	}
	if len(modules.problems) > 0 {
		return nil, fmt.Errorf("type-check the Dispatch server: %w", errors.Join(modules.problems...))
	}

	constants, err := stringConstants(modules.sources)
	if err != nil {
		return nil, err
	}
	copyLock, ok := constants["docs.projectCopiesLock"]
	if !ok {
		return nil, errors.New("docs.projectCopiesLock, the statement the copy lock is taken with, is gone: point the guard at its replacement")
	}
	copyLock = sqlWhitespace.ReplaceAllString(strings.ToLower(copyLock), " ")
	graph := newLockGraph(root, modules, constants)
	for _, name := range ownTransactionFunctions {
		fn := graph.named[name]
		if fn == nil {
			return nil, fmt.Errorf("%s, which ownTransactionFunctions lists as running in a transaction of its own, is gone: point the list at its replacement", name)
		}
		fn.ownTransaction = true
	}
	for _, fn := range graph.functions {
		fn.seeds = statementLocks(fn, constants, copyLock)
		fn.reach = fn.seeds
	}
	for changed := true; changed; {
		changed = false
		for _, fn := range graph.functions {
			reach := fn.reach
			for _, callees := range graph.calls(fn) {
				for _, callee := range callees {
					reach |= callee.reach
				}
			}
			if reach != fn.reach {
				fn.reach, changed = reach, true
			}
		}
	}
	return graph, nil
}

// listModule runs `go list -deps -export` over patterns in the envoy module's root in the checkout
// and returns that root with the importer of what it listed: each package of the module is
// type-checked from its source when imported, recording into info, and every other package is
// imported from its export data. Nothing is checked until a caller imports a package.
func listModule(info *types.Info, patterns ...string) (string, *moduleImporter, error) {
	dir, err := testcheckout.Find()
	if err != nil {
		return "", nil, err
	}
	root, err := filepath.Abs(filepath.Join(dir, "../../.."))
	if err != nil {
		return "", nil, err
	}
	command := exec.Command("go", append([]string{"list", "-deps", "-export", "-json=ImportPath,Dir,GoFiles,Export,Module,DepOnly"}, patterns...)...)
	command.Dir = root
	var stderr strings.Builder
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		return "", nil, fmt.Errorf("list %s: %w\n%s", strings.Join(patterns, " "), err, stderr.String())
	}
	listed := map[string]listedPackage{}
	decoder := json.NewDecoder(bytes.NewReader(output))
	for {
		var pkg listedPackage
		if err := decoder.Decode(&pkg); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return "", nil, fmt.Errorf("decode go list: %w", err)
		}
		listed[pkg.ImportPath] = pkg
	}
	fset := token.NewFileSet()
	return root, &moduleImporter{
		fset:   fset,
		listed: listed,
		exported: importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
			pkg, ok := listed[path]
			if !ok || pkg.Export == "" {
				return nil, fmt.Errorf("no export data for %s", path)
			}
			return os.Open(pkg.Export)
		}),
		checked: map[string]*types.Package{},
		info:    info,
	}, nil
}

// newLockGraph builds the call graph over the packages modules type-checked from source, as the
// copy-lock guard (buildCopyLockGraph) reads it: the module's concrete types, the candidates for
// an interface method call; every function, method and function literal (addFile); and the
// functions each variable and struct field stores (addStored, addHanded). It reads no lock: what
// each function takes is the copy-lock guard's own pass over the graph.
func newLockGraph(root string, modules *moduleImporter, constants map[string]string) *lockGraph {
	graph := &lockGraph{
		root:            root,
		info:            modules.info,
		sources:         modules.sources,
		constants:       constants,
		named:           map[string]*lockFunction{},
		declared:        map[*types.Func]*lockFunction{},
		literals:        map[*ast.FuncLit]*lockFunction{},
		stored:          map[*types.Var][]*lockFunction{},
		fieldParams:     map[*types.Var][]*types.Var{},
		implementations: map[*types.Func][]*lockFunction{},
	}
	for _, pkg := range modules.checked {
		for _, name := range pkg.Scope().Names() {
			typeName, ok := pkg.Scope().Lookup(name).(*types.TypeName)
			if !ok || typeName.IsAlias() || types.IsInterface(typeName.Type()) {
				continue
			}
			if named, ok := typeName.Type().(*types.Named); ok && named.TypeParams().Len() == 0 {
				graph.concrete = append(graph.concrete, named, types.NewPointer(named))
			}
		}
	}
	for _, source := range modules.sources {
		graph.addFile(source)
	}
	for _, source := range modules.sources {
		graph.addStored(source)
	}
	graph.addHanded()
	return graph
}

// addFile registers every function, method and function literal source declares, including the
// literals in package-level declarations (var decode = func(...) {...}), which a call through the
// variable runs like any other stored function.
func (g *lockGraph) addFile(source moduleSource) {
	pkg := source.file.Name.Name
	for _, declared := range source.file.Decls {
		switch decl := declared.(type) {
		case *ast.GenDecl:
			g.addLiterals(source, pkg, decl, "package "+pkg)
		case *ast.FuncDecl:
			if decl.Body == nil {
				continue
			}
			object, ok := g.info.Defs[decl.Name].(*types.Func)
			if !ok {
				continue
			}
			fn := &lockFunction{name: functionName(object), pkg: pkg, body: decl.Body, source: source}
			g.add(fn)
			g.named[fn.name] = fn
			g.declared[object] = fn
			g.addLiterals(source, pkg, decl.Body, fn.name)
		}
	}
}

// addLiterals registers every function literal inside node, naming each after where it is.
func (g *lockGraph) addLiterals(source moduleSource, pkg string, node ast.Node, where string) {
	ast.Inspect(node, func(node ast.Node) bool {
		if lit, ok := node.(*ast.FuncLit); ok {
			fn := &lockFunction{
				name: fmt.Sprintf("the function literal at %s in %s", g.line(source, lit), where),
				pkg:  pkg, body: lit.Body, source: source,
			}
			g.add(fn)
			g.literals[lit] = fn
		}
		return true
	})
}

func (g *lockGraph) add(fn *lockFunction) {
	g.functions = append(g.functions, fn)
}

func (g *lockGraph) line(source moduleSource, node ast.Node) string {
	path, err := filepath.Rel(g.root, source.path)
	if err != nil {
		path = source.path
	}
	return filepath.ToSlash(path) + ":" + strconv.Itoa(source.positions.Position(node.Pos()).Line)
}

// functionName is a declared function's name as the guard reports it: docs.lockProjectCopies,
// docs.Service.SettleCopiesOf.
func functionName(fn *types.Func) string {
	name := fn.Pkg().Name() + "."
	if receiver := fn.Signature().Recv(); receiver != nil {
		recv := receiver.Type()
		if pointer, ok := recv.(*types.Pointer); ok {
			recv = pointer.Elem()
		}
		if named, ok := recv.(*types.Named); ok {
			name += named.Obj().Name() + "."
		}
	}
	return name + fn.Name()
}

// addStored records the functions source stores in a variable or a struct field: assigned,
// declared with one, or written into a struct literal, the functions a call returns included
// (returnedBy), as going.Request's Search and Bodies are filled.
func (g *lockGraph) addStored(source moduleSource) {
	store := func(target types.Object, value ast.Expr) {
		variable, ok := target.(*types.Var)
		if !ok {
			return
		}
		if local, ok := g.info.Uses[identOf(value)].(*types.Var); ok && variable.IsField() && !local.IsField() {
			field := variable.Origin()
			g.fieldParams[field] = append(g.fieldParams[field], local)
		}
		functions := g.functionValue(value)
		if call, ok := ast.Unparen(value).(*ast.CallExpr); ok && len(functions) == 0 {
			functions = g.returnedBy(call)
		}
		if len(functions) > 0 {
			variable = variable.Origin()
			g.stored[variable] = append(g.stored[variable], functions...)
		}
	}
	ast.Inspect(source.file, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.AssignStmt:
			if len(n.Lhs) != len(n.Rhs) {
				break
			}
			for index, value := range n.Rhs {
				switch target := ast.Unparen(n.Lhs[index]).(type) {
				case *ast.Ident:
					if object := g.info.Defs[target]; object != nil {
						store(object, value)
					} else {
						store(g.info.Uses[target], value)
					}
				case *ast.SelectorExpr:
					if selection, ok := g.info.Selections[target]; ok {
						store(selection.Obj(), value)
					} else {
						store(g.info.Uses[target.Sel], value)
					}
				}
			}
		case *ast.ValueSpec:
			for index, value := range n.Values {
				if index < len(n.Names) {
					store(g.info.Defs[n.Names[index]], value)
				}
			}
		case *ast.KeyValueExpr:
			if key, ok := n.Key.(*ast.Ident); ok {
				store(g.info.Uses[key], n.Value)
			}
		}
		return true
	})
}

// resolve answers the object expr names beside its bodies because its callers count from that
// object: functionValue counts no variable, and lockGraph.callees reads the function to leave out
// what Go and AfterFunc run on another goroutine.
func (g *lockGraph) resolve(expr ast.Expr) ([]*lockFunction, types.Object) {
	expr = ast.Unparen(expr)
	switch generic := expr.(type) {
	case *ast.IndexExpr:
		expr = ast.Unparen(generic.X)
	case *ast.IndexListExpr:
		expr = ast.Unparen(generic.X)
	}
	var object types.Object
	switch e := expr.(type) {
	case *ast.FuncLit:
		return g.literal(e), nil
	case *ast.Ident:
		object = g.info.Uses[e]
	case *ast.SelectorExpr:
		if selection, ok := g.info.Selections[e]; ok {
			object = selection.Obj()
		} else {
			object = g.info.Uses[e.Sel]
		}
	}
	switch named := object.(type) {
	case *types.Func:
		return g.funcTargets(named), named
	case *types.Var:
		return g.stored[named.Origin()], named
	}
	return nil, nil
}

// addHanded fills each field fieldParams names with the functions the module's calls of a declared
// function hand the parameter it was written from, or a parameter that parameter is handed on to
// (newMentionSender hands its send to newMentionSenderOn, which stores it): a function written in
// place or named, or one a call returns.
func (g *lockGraph) addHanded() {
	if len(g.fieldParams) == 0 {
		return
	}
	fields := map[*types.Var][]*types.Var{}
	for field, locals := range g.fieldParams {
		for _, local := range locals {
			fields[local] = append(fields[local], field)
		}
	}
	type handed struct {
		param    *types.Var
		argument ast.Expr
	}
	var calls []handed
	onward := map[*types.Var][]*types.Var{}
	for _, source := range g.sources {
		ast.Inspect(source.file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			_, object := g.resolve(call.Fun)
			fn, ok := object.(*types.Func)
			if !ok {
				return true
			}
			signature, _ := fn.Origin().Type().(*types.Signature)
			if signature == nil {
				return true
			}
			for index, argument := range call.Args {
				if index >= signature.Params().Len() {
					break
				}
				param := signature.Params().At(index)
				if local, ok := g.info.Uses[identOf(argument)].(*types.Var); ok && !local.IsField() {
					onward[local] = append(onward[local], param)
				}
				calls = append(calls, handed{param, argument})
			}
			return true
		})
	}
	var reach func(v *types.Var, seen map[*types.Var]bool) []*types.Var
	reach = func(v *types.Var, seen map[*types.Var]bool) []*types.Var {
		if seen[v] {
			return nil
		}
		seen[v] = true
		targets := slices.Clone(fields[v])
		for _, next := range onward[v] {
			targets = append(targets, reach(next, seen)...)
		}
		return targets
	}
	for _, call := range calls {
		targets := reach(call.param, map[*types.Var]bool{})
		if len(targets) == 0 {
			continue
		}
		functions := g.functionValue(call.argument)
		if inner, ok := ast.Unparen(call.argument).(*ast.CallExpr); ok && len(functions) == 0 {
			functions = g.returnedBy(inner)
		}
		for _, field := range targets {
			g.stored[field] = append(g.stored[field], functions...)
		}
	}
}

// identOf is expr's identifier, nil when expr is no plain name.
func identOf(expr ast.Expr) *ast.Ident {
	ident, _ := ast.Unparen(expr).(*ast.Ident)
	return ident
}

// returnedBy is the module's functions a call of call.Fun returns: each function value a return of
// its bodies gives, written in place or the value a call there returns in turn, a few calls deep.
func (g *lockGraph) returnedBy(call *ast.CallExpr) []*lockFunction {
	bodies, _ := g.resolve(call.Fun)
	return g.returnedFrom(bodies, 3)
}

// returnedFrom is the functions bodies return, following a returned call depth calls deep.
func (g *lockGraph) returnedFrom(bodies []*lockFunction, depth int) []*lockFunction {
	var returned []*lockFunction
	for _, body := range bodies {
		ast.Inspect(body.body, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.FuncLit:
				return false
			case *ast.ReturnStmt:
				for _, result := range n.Results {
					if functions := g.functionValue(result); len(functions) > 0 {
						returned = append(returned, functions...)
					} else if inner, ok := ast.Unparen(result).(*ast.CallExpr); ok && depth > 0 {
						next, _ := g.resolve(inner.Fun)
						returned = append(returned, g.returnedFrom(next, depth-1)...)
					}
				}
			}
			return true
		})
	}
	return returned
}

// A route table names its handler, and lockGraph.callees counts a function passed to a call, only
// where the function is written in place, so functionValue counts nothing a variable or field stores.
func (g *lockGraph) functionValue(value ast.Expr) []*lockFunction {
	bodies, object := g.resolve(value)
	if _, variable := object.(*types.Var); variable {
		return nil
	}
	return bodies
}

// literal is the body lit runs. addFile registers every literal in the module's files, so none
// should be missing; one that is (a declaration shape addFile does not walk) yields nothing rather
// than a nil function the reach fixpoint would dereference.
func (g *lockGraph) literal(lit *ast.FuncLit) []*lockFunction {
	if fn, ok := g.literals[lit]; ok {
		return []*lockFunction{fn}
	}
	return nil
}

// funcTargets is the module's bodies a call of fn runs: its own, or, for an interface method,
// every method of this module's types that implements it.
func (g *lockGraph) funcTargets(fn *types.Func) []*lockFunction {
	fn = fn.Origin()
	receiver := fn.Signature().Recv()
	if receiver == nil || !types.IsInterface(receiver.Type()) {
		if body, ok := g.declared[fn]; ok {
			return []*lockFunction{body}
		}
		return nil
	}
	if implementations, ok := g.implementations[fn]; ok {
		return implementations
	}
	var implementations []*lockFunction
	iface, _ := receiver.Type().Underlying().(*types.Interface)
	for _, candidate := range g.concrete {
		if iface == nil || !types.Implements(candidate, iface) {
			continue
		}
		object, _, _ := types.LookupFieldOrMethod(candidate, true, fn.Pkg(), fn.Name())
		method, ok := object.(*types.Func)
		if !ok {
			continue
		}
		if body, ok := g.declared[method.Origin()]; ok && !slices.Contains(implementations, body) {
			implementations = append(implementations, body)
		}
	}
	g.implementations[fn] = implementations
	return implementations
}

// statementLocks is what fn's own statements take, read from the SQL they run, not counting the
// function literals inside it, which are functions of their own.
func statementLocks(fn *lockFunction, constants map[string]string, copyLock string) lockEffect {
	var effect lockEffect
	ast.Inspect(fn.body, func(node ast.Node) bool {
		if _, ok := node.(*ast.FuncLit); ok {
			return false
		}
		expression, ok := node.(ast.Expr)
		if !ok {
			return true
		}
		text, ok := literalText(expression, fn.pkg, constants)
		if !ok {
			return true
		}
		statement := sqlWhitespace.ReplaceAllString(strings.ToLower(text), " ")
		if strings.Contains(statement, copyLock) {
			effect |= takesCopyLock
		}
		if pendingRowWrite.MatchString(statement) {
			effect |= takesPendingRow
		}
		if eventInsert.MatchString(statement) {
			effect |= appendsEvent
		}
		return false
	})
	return effect
}

// calls lists, for each call fn makes on its own goroutine, the bodies it may run.
func (g *lockGraph) calls(fn *lockFunction) [][]*lockFunction {
	var calls [][]*lockFunction
	ast.Inspect(fn.body, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.FuncLit, *ast.GoStmt:
			return false
		case *ast.CallExpr:
			calls = append(calls, g.callees(n))
		}
		return true
	})
	return calls
}

// callees leaves out a function a call hands to Go or AfterFunc, whose locks are another
// goroutine's (TestCopyLockComesBeforeEveryPendingRowAndEvent). The named bodies are copied, since
// funcTargets and stored hand out the slices they keep.
func (g *lockGraph) callees(call *ast.CallExpr) []*lockFunction {
	direct, object := g.resolve(call.Fun)
	callees := slices.Clone(direct)
	named, _ := object.(*types.Func)
	async := named != nil && (named.Name() == "Go" ||
		(named.Name() == "AfterFunc" && named.Pkg() != nil && slices.Contains(afterFuncPackages, named.Pkg().Path())))
	if !async {
		for _, argument := range call.Args {
			callees = append(callees, g.functionValue(argument)...)
		}
	}
	return callees
}

// taken is what a path through a function has taken so far, and where it first took it.
type taken struct {
	effect lockEffect
	first  string
}

func (a taken) union(b taken) taken {
	if a.first == "" {
		a.first = b.first
	}
	a.effect |= b.effect
	return a
}

// orderCheck reads one function body in statement order (see
// TestCopyLockComesBeforeEveryPendingRowAndEvent).
type orderCheck struct {
	graph    *lockGraph
	fn       *lockFunction
	now      taken
	offences []string
}

func (g *lockGraph) orderOffences(fn *lockFunction) []string {
	check := &orderCheck{graph: g, fn: fn}
	check.statements(fn.body.List, taken{})
	return check.offences
}

// statements reads list from what was taken before it, returning what is taken after it and
// whether every path through it ends.
func (c *orderCheck) statements(list []ast.Stmt, before taken) (taken, bool) {
	for _, statement := range list {
		var ended bool
		before, ended = c.statement(statement, before)
		if ended {
			return before, true
		}
	}
	return before, false
}

func (c *orderCheck) statement(statement ast.Stmt, before taken) (taken, bool) {
	c.now = before
	switch s := statement.(type) {
	case *ast.ReturnStmt:
		for _, result := range s.Results {
			c.evaluate(result)
		}
		return c.now, true
	case *ast.BlockStmt:
		return c.statements(s.List, before)
	case *ast.LabeledStmt:
		return c.statement(s.Stmt, before)
	case *ast.GoStmt, *ast.DeferStmt, *ast.EmptyStmt:
		return before, false
	case *ast.ExprStmt:
		c.evaluate(s.X)
		if call, ok := s.X.(*ast.CallExpr); ok {
			if ident, ok := call.Fun.(*ast.Ident); ok && ident.Name == "panic" {
				return c.now, true
			}
		}
		return c.now, false
	case *ast.IfStmt:
		if s.Init != nil {
			before, _ = c.statement(s.Init, before)
		}
		c.now = before
		c.evaluate(s.Cond)
		before = c.now
		thenAfter, thenEnded := c.statements(s.Body.List, before)
		elseAfter, elseEnded := before, false
		if s.Else != nil {
			elseAfter, elseEnded = c.statement(s.Else, before)
		}
		return merged([]taken{thenAfter, elseAfter}, []bool{thenEnded, elseEnded})
	case *ast.ForStmt:
		if s.Init != nil {
			before, _ = c.statement(s.Init, before)
		}
		c.now = before
		c.evaluate(s.Cond)
		before = c.now
		once, _ := c.statements(s.Body.List, before)
		if s.Post != nil {
			once, _ = c.statement(s.Post, once)
		}
		again, _ := c.statements(s.Body.List, before.union(once))
		return before.union(once).union(again), false
	case *ast.RangeStmt:
		c.evaluate(s.X)
		before = c.now
		once, _ := c.statements(s.Body.List, before)
		again, _ := c.statements(s.Body.List, before.union(once))
		return before.union(once).union(again), false
	case *ast.SwitchStmt:
		if s.Init != nil {
			before, _ = c.statement(s.Init, before)
		}
		c.now = before
		c.evaluate(s.Tag)
		return c.clauses(s.Body, c.now)
	case *ast.TypeSwitchStmt:
		if s.Init != nil {
			before, _ = c.statement(s.Init, before)
		}
		before, _ = c.statement(s.Assign, before)
		return c.clauses(s.Body, before)
	case *ast.SelectStmt:
		return c.clauses(s.Body, before)
	default:
		c.evaluate(statement)
		return c.now, false
	}
}

// clauses reads a switch's or select's clauses, each from before; a switch with no default can
// also run none of them.
func (c *orderCheck) clauses(body *ast.BlockStmt, before taken) (taken, bool) {
	var afters []taken
	var ended []bool
	exhaustive := false
	for _, clause := range body.List {
		start := before
		var list []ast.Stmt
		switch typed := clause.(type) {
		case *ast.CaseClause:
			exhaustive = exhaustive || typed.List == nil
			c.now = start
			for _, expression := range typed.List {
				c.evaluate(expression)
			}
			start, list = c.now, typed.Body
		case *ast.CommClause:
			exhaustive = exhaustive || typed.Comm == nil
			if typed.Comm != nil {
				start, _ = c.statement(typed.Comm, start)
			}
			list = typed.Body
		}
		after, end := c.statements(list, start)
		afters, ended = append(afters, after), append(ended, end)
	}
	if !exhaustive {
		afters, ended = append(afters, before), append(ended, false)
	}
	return merged(afters, ended)
}

func merged(afters []taken, ended []bool) (taken, bool) {
	var result taken
	all := true
	for index, after := range afters {
		if ended[index] {
			continue
		}
		all = false
		result = result.union(after)
	}
	return result, all
}

// evaluate reads the calls in node in the order they run: a call's receiver and arguments before
// the call. A function literal runs only where it is called or passed.
func (c *orderCheck) evaluate(node ast.Node) {
	if node == nil {
		return
	}
	ast.Inspect(node, func(child ast.Node) bool {
		switch n := child.(type) {
		case *ast.FuncLit:
			return false
		case *ast.CallExpr:
			switch fun := ast.Unparen(n.Fun).(type) {
			case *ast.SelectorExpr:
				c.evaluate(fun.X)
			case *ast.FuncLit:
			default:
				c.evaluate(fun)
			}
			for _, argument := range n.Args {
				c.evaluate(argument)
			}
			c.call(n)
			return false
		}
		return true
	})
}

func (c *orderCheck) call(call *ast.CallExpr) {
	// held leaves out what a function running in a transaction of its own takes: that
	// transaction has committed once the call returns.
	var effect, held lockEffect
	for _, callee := range c.graph.callees(call) {
		effect |= callee.reach
		if !callee.ownTransaction {
			held |= callee.reach
		}
	}
	callee := types.ExprString(call.Fun)
	if effect&takesCopyLock != 0 && c.now.effect&(takesPendingRow|appendsEvent) != 0 {
		c.offences = append(c.offences, fmt.Sprintf("%s: %s calls %s, which takes the copy lock, after %s",
			c.graph.line(c.fn.source, call), c.fn.name, callee, c.now.first))
	}
	if held &^= takesCopyLock; held != 0 {
		if c.now.first == "" {
			c.now.first = fmt.Sprintf("%s, which takes %s (%s)", callee, held, c.graph.line(c.fn.source, call))
		}
		c.now.effect |= held
	}
}
