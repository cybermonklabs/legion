//go:build !race

// The guard is static, as keyed_write_guard_test.go's is: it reads the module's source and its
// migrations, so the race detector adds nothing to it.

package api

//ci:reads packages/envoy/**/*.go !**/*_test.go `packages/envoy/internal/dispatch/api/module_source_test.go#scanModuleSources` walks packages/envoy (infra, testdata and all) and parses every .go file it finds but the test files, for `packages/envoy/internal/dispatch/api/legion_fence_guard_test.go#TestOnlyTheRaiseWritesTheFence`, which reads each statement of them that writes legion_fences
//ci:reads packages/envoy/internal/dispatch/store/migrations/*.sql `packages/envoy/internal/dispatch/api/legion_fence_guard_test.go#fenceMigrationWrites`, which TestOnlyTheRaiseWritesTheFence calls, reads every migration for its statements that write legion_fences

import (
	"fmt"
	"go/ast"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The one writer of legion_fences (dispatch://INFRA-7307, R2: only the raise moves a fence): the
// function legion.RaiseFence, in the file that declares it.
const (
	fenceWriterFile     = "internal/dispatch/legion/fence.go"
	fenceWriterPackage  = "legion"
	fenceWriterFunction = "RaiseFence"
)

// fenceTable names legion_fences in a statement as the scan reads it, lower-cased: bare, after a
// schema, or quoted.
var fenceTable = regexp.MustCompile(`\blegion_fences\b`)

// TestOnlyTheRaiseWritesTheFence (plan, Inventories: only the raise writes a fence) reads every
// statement of the module as the other static guards read one (sqlStatementsByFunction over the
// module's non-test Go files, moduleSources, its constants in place), and every statement that
// writeStatement matches and that names legion_fences must be in legion.RaiseFence: in its own
// body, or a package-level value of fence.go that its body names (its raiseWrite). A statement of a
// migration is allowed too (fenceMigrationWrites). Every one found is logged with where it is. A
// test writes the fence directly on purpose, to seed a state, so test sources are outside the scan,
// as TestOnlyQueueReviewWritesReviews leaves them. The scan must see RaiseFence's own write, or it
// would pass by seeing nothing.
func TestOnlyTheRaiseWritesTheFence(t *testing.T) {
	t.Parallel()
	sources := moduleSources(t)
	constants, err := stringConstants(sources)
	if err != nil {
		t.Fatal(err)
	}
	var found, offences []string
	inRaise := 0
	for _, source := range sources {
		path := strings.TrimPrefix(filepath.ToSlash(source.path), moduleRoot+"/")
		writer := strings.HasSuffix(path, fenceWriterFile) && source.file.Name.Name == fenceWriterPackage
		var named map[string]bool
		if writer {
			named = namesInFunction(source.file, fenceWriterFunction)
		}
		for _, located := range sqlStatementsByFunction(source.file, constants) {
			if !writeStatement.MatchString(located.statement) || !fenceTable.MatchString(located.statement) {
				continue
			}
			site := path + ", " + statementSite(located) + ": " + located.statement
			switch {
			case writer && located.function == fenceWriterFunction:
				inRaise++
				found = append(found, site)
			case writer && located.function == "" && named[located.value]:
				found = append(found, site)
			default:
				offences = append(offences, site)
			}
		}
	}
	migrations, err := fenceMigrationWrites(moduleRoot)
	if err != nil {
		t.Fatal(err)
	}
	found = append(found, migrations...)
	// A constant's declaration reads as its statement twice, by its name and by its value.
	slices.Sort(found)
	for _, site := range slices.Compact(found) {
		t.Logf("a write of legion_fences where it may be: %s", site)
	}
	slices.Sort(offences)
	offences = slices.Compact(offences)
	if len(migrations) == 0 {
		t.Logf("no migration writes legion_fences")
	}
	if len(offences) > 0 {
		t.Fatalf("only legion.RaiseFence (%s) and the migrations may write legion_fences, and these statements also do:\n\t%s\n"+
			"Raise a fence through legion.RaiseFence instead: it waits on the fence's gate for every transaction of an "+
			"older epoch and refuses beside a process that does not check the fence, and a write anywhere else moves "+
			"the fence past both.", fenceWriterFile, strings.Join(offences, "\n\t"))
	}
	if inRaise == 0 {
		t.Fatalf("the scan finds no write of legion_fences in legion.RaiseFence (%s): if its statement moved, or is "+
			"built around a value the scan cannot resolve, this guard now passes by seeing nothing", fenceWriterFile)
	}
}

// namesInFunction is every identifier the body of file's top-level function name uses: the
// package-level values whose statements are that function's.
func namesInFunction(file *ast.File, name string) map[string]bool {
	names := map[string]bool{}
	for _, declared := range file.Decls {
		function, ok := declared.(*ast.FuncDecl)
		if !ok || function.Recv != nil || function.Name.Name != name || function.Body == nil {
			continue
		}
		ast.Inspect(function.Body, func(node ast.Node) bool {
			if ident, ok := node.(*ast.Ident); ok {
				names[ident.Name] = true
			}
			return true
		})
	}
	return names
}

// statementSite names where a located statement is: its function, or the package-level value it
// is the value of.
func statementSite(located locatedStatement) string {
	switch {
	case located.function != "":
		return "in the function " + located.function
	case located.value != "":
		return "in the value " + located.value
	}
	return "outside any function or value"
}

// fenceMigrationWrites is every statement of the module's migrations under root that
// writeStatement matches and that names legion_fences, each with the migration it is in: a
// migration's text with its comments blanked by PostgreSQL's lexical rules (sqlCode), lower-cased,
// its whitespace collapsed, and cut at each semicolon. A function's body is cut too, which leaves
// each of its statements whole.
func fenceMigrationWrites(root string) ([]string, error) {
	paths, err := filepath.Glob(filepath.Join(root, "internal", "dispatch", "store", "migrations", "*.sql"))
	if err != nil {
		return nil, err
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("no migrations under %s", root)
	}
	slices.Sort(paths)
	var writes []string
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		text := sqlWhitespace.ReplaceAllString(strings.ToLower(sqlCode(string(data))), " ")
		for statement := range strings.SplitSeq(text, ";") {
			statement = strings.TrimSpace(statement)
			if writeStatement.MatchString(statement) && fenceTable.MatchString(statement) {
				writes = append(writes, strings.TrimPrefix(filepath.ToSlash(path), filepath.ToSlash(root)+"/")+": "+statement)
			}
		}
	}
	return writes, nil
}

// fenceGuardStops are the functions TestNoDaemonRouteWritesOutsideAFencedTransaction does not
// follow from a daemon route's handler, each with the reason what it runs is no write of the
// daemon's that the fence must check; beside them the guard leaves the shared pool's own statement
// methods, which it judges at their call sites as the keyed layer's guard does
// (keyedWriteGuardStops' store.Pool entries).
var fenceGuardStops = map[string]string{
	// Resolving the caller writes the credential's and the person's own bookkeeping (a personal
	// token's last use, a sign-in's person and session rows). A daemon's broker token is resolved
	// before the fence's first check reads it (decideBrokerToken, legionDaemonProject), and what
	// the resolution writes is the caller's, not the write's (spec, "The first check: the
	// request": the caller's own bookkeeping, such as a spent proof of a broker token, is not the
	// write's).
	"api.server.optionalActor": "the caller's own bookkeeping, resolved before the fence's first check",
}

// fenceGuardAllowed are the bare writes of the store's pool a daemon route may make outside a
// transaction, each with the reason it is no change of the write's own that a raise must order
// (spec, "The guarantee": what can follow a raise is not the write's own change, and the statements
// a handler sends outside a transaction to complete a write that committed are named there: the
// display and version trees of a document version, a read mark).
var fenceGuardAllowed = map[string]string{
	// A read mark: the head rows of the pull requests whose links a committed issue write changed,
	// left unread for the delivery reconcile's next pass (api's leaveRelinkedHeadsUnread), after
	// that write's own transaction committed, whose step judged it. It changes no row the write
	// owns, is idempotent, and a failure is only logged.
	"delivery.Attributor.LeaveLinkedHeadsUnread": "a read mark of the pull request heads of the links a committed issue write changed, after its fenced commit",
	// The display trees of a text a committed write stored, written after that write's fenced
	// transaction committed (api's storeDisplayTrees, docs' storeVersionTrees), and the trees a
	// read made for itself, written after its answer (api's displayTreeReader): the reading of a
	// text, keyed by the text itself and inserted `on conflict do nothing`, so a row never written
	// costs a reader one markdown parse; a failure is only logged, and no write is undone for it.
	"texttrees.Table.StoreModeTrees": "the display and version trees of a text a committed write stored, after its fenced commit",
}

// TestNoDaemonRouteWritesOutsideAFencedTransaction (plan, Inventories: every daemon route's write
// commits in a fenced transaction) holds what the fence's second check rests on: the Legion fence's
// step runs in each transaction the shared pool opens for a daemon's write (store.WithFenceStep),
// and a statement a handler sends on the pool outside a transaction commits on its own and runs no
// step, so a deposed daemon's write could commit it after a raise returned. It walks the handler of
// each route the daemon's client calls (daemonClientWriteRoutes), keyed or not, with the keyed
// layer's walker (newWriteGuard: TestEveryKeyedWriteCommitsInsideATransactionTheMarkHooks says how
// it follows a handler and what it refuses) and refuses every bare write it reaches, of the shared
// pool or of any other pool or connection, and every transaction of another pool, but those
// fenceGuardStops and fenceGuardAllowed name with their reasons. It must see each route's handler
// and the writes behind them, or it would pass by seeing nothing.
func TestNoDaemonRouteWritesOutsideAFencedTransaction(t *testing.T) {
	t.Parallel()
	daemon := map[string]bool{}
	for _, route := range daemonClientWriteRoutes(t, (&server{deps: Deps{TestHooksEnabled: true}}).routes()) {
		daemon[route.Name] = true
	}
	stops := maps.Clone(fenceGuardStops)
	for name, reason := range keyedWriteGuardStops {
		if strings.HasPrefix(name, "store.Pool.") {
			stops[name] = reason
		}
	}
	guard := newWriteGuard(t, daemon, stops, fenceGuardAllowed)
	var offences []string
	for _, offence := range guard.offences() {
		offences = append(offences, offence.at+" in "+offence.function+": "+offence.why)
	}
	slices.Sort(offences)
	offences = slices.Compact(offences)
	if len(offences) > 0 {
		t.Errorf("a route the Legion daemon's client calls reaches a write outside the transactions the fence's step runs in:\n\t%s\n"+
			"Make the write inside a transaction of the shared pool (s.begin, store.Pool.Begin), whose commit runs the "+
			"fence's step, or name it in fenceGuardAllowed with the reason it is no change of the daemon's write.",
			strings.Join(offences, "\n\t"))
	}
	for _, route := range slices.Sorted(maps.Keys(daemon)) {
		if guard.routes[route] == nil {
			t.Errorf("the guard finds no handler for %s, a route the daemon's client calls", route)
		}
	}
	for _, function := range []string{"api.server.writeIssue", "api.server.storeArtifact", "api.server.createStoredMessage", "api.server.claimWrite"} {
		if !guard.reaches(function) {
			t.Errorf("the guard does not follow a daemon route's handler to %s", function)
		}
	}
	if len(guard.poolStatements) == 0 {
		t.Error("the guard sees no bare pool statement behind the daemon's routes, which read through several")
	}
	// Each entry of the two lists is one the walk needs: a stop it met, and an allowed function
	// it reaches, so neither list keeps an exception no daemon route has.
	for _, name := range slices.Sorted(maps.Keys(fenceGuardStops)) {
		if !guard.stopped[name] {
			t.Errorf("fenceGuardStops names %s, which no daemon route's handler reaches", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(fenceGuardAllowed)) {
		if !guard.reaches(name) {
			t.Errorf("fenceGuardAllowed names %s, which no daemon route's handler reaches", name)
		}
	}
}
