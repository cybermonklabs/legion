//go:build !race

// The guard is static, as the copy-lock guard it shares a graph with: the race detector adds
// nothing to it.

package api

import (
	"fmt"
	"go/ast"
	"go/types"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// writeStatement is SQL that writes a row: an insert, an update (not a FOR UPDATE lock), a delete,
// a merge or a truncate, anywhere in the statement, a CTE's included.
var writeStatement = regexp.MustCompile(
	`\b(?:insert into|delete from|merge into|truncate)\b|\bupdate [a-z_."]+(?: (?:as )?[a-z_]+)? set\b`)

// sqlFunctionDefinition is a migration's create function: its name, and its dollar-quoted body.
var sqlFunctionDefinition = regexp.MustCompile(
	`(?is)create\s+(?:or\s+replace\s+)?function\s+([a-z_][a-z0-9_]*)\s*\(.*?\$\$(.*?)\$\$`)

// sharedPool is the shared pool's type: its transactions take the commit step a keyed request's
// context carries (store.WithBeforeCommit), and its bare statements do not.
const sharedPool = "github.com/sjawhar/envoy/internal/dispatch/store.Pool"

// backgroundTracker is the type of the server's background tracker, whose Go runs a function on a
// goroutine of its own; detachedField is that tracker, the one field of that type whose Go runs its
// function after the handler's commit step has ended.
const (
	backgroundTracker = "github.com/sjawhar/envoy/internal/dispatch/duty.Work"
	detachedField     = "github.com/sjawhar/envoy/internal/dispatch/api.server.detached"
)

// poolStatementReceivers are the types whose statement methods run SQL outside any transaction of
// the shared pool, so outside the commit step: the shared pool's own bare statements, and every
// pool or connection handed out beside it, whose transactions the step never joins either.
var poolStatementReceivers = map[string]bool{
	sharedPool:                             true,
	"github.com/jackc/pgx/v5/pgxpool.Pool": true,
	"github.com/jackc/pgx/v5/pgxpool.Conn": true,
	"github.com/jackc/pgx/v5.Conn":         true,
}

// keyedWriteGuardStops are the functions the guard does not follow, each with the reason what it
// runs is no write of the request's.
var keyedWriteGuardStops = map[string]string{
	// Resolving the caller writes the credential's and the person's own bookkeeping (a personal
	// token's last use, a sign-in's person and session rows). keyedWrites resolves a keyed
	// request's caller before its key is claimed and hands the handler that resolution
	// (resolvedCallerKey), so none of it runs under the key.
	"api.server.optionalActor": "the caller is resolved before the key is claimed",
	// The pull requests GitHub names for a recorded result's commit, read and stored after that
	// result's own transaction committed and marked the request's key. The rows are keyed
	// (repo, number) and hold what GitHub says, so a repeat after a takeover writes exactly the
	// same rows; a failure is only logged, and the result is never undone for it.
	"api.server.readThroughPullRequests": "stores what GitHub says about a commit's pull requests, after the result marked its key",
	// A document's newest version at a cut, read in one batch of one or two selects on the bare pool
	// (versionAtTheCut), only where the context carries a cut: by the text read (documentText),
	// which the answers of PATCH /api/v2/artifacts/{id} and of the /api/v2 uploads share through
	// artifactRowsV2, by the block route and by the checks' read.
	// At a cut the store
	// sends the batch in a read-only transaction of its own (store.Pool.SendBatch), which refuses
	// every write.
	"api.server.versionAtTheCut": "reads at a cut, which no keyed write's context carries",
	// The pool itself: its statement methods are what the guard looks for at their call sites.
	"store.Pool.Exec": "", "store.Pool.Query": "", "store.Pool.QueryRow": "", "store.Pool.SendBatch": "",
	"store.Pool.CopyFrom": "", "store.Pool.Begin": "", "store.Pool.BeginTx": "", "store.Pool.begin": "",
}

// keyedWriteGuardAllowed are the bare writes a keyed route may make, each with the reason the
// request's key needs no mark from it.
var keyedWriteGuardAllowed = map[string]string{
	// The display tree of a text a committed write stored, written after that write's transaction
	// marked the key (api's storeDisplayTrees), and the trees a read
	// made for itself, written after its answer (api's displayTreeReader). Both end in the one
	// statement below. It is the reading of a text, keyed by the text itself and inserted
	// `on conflict do nothing`, so a repeat after a takeover writes nothing and a row never
	// written costs a reader one markdown parse; a failure is only logged, and no write is
	// undone for it.
	"texttrees.Table.StoreModeTrees": "stores the reading of a text a committed write stored, idempotent and never undoing that write",
	// The count of this process's queued conditional edits of one document, written again as the
	// edit leaves the queue (docs.Service.releaseConditionalEdit): bookkeeping of the queue, never
	// the request's own work, written without the queue lock on a detached context after the edit.
	// A failure is only logged, the other processes read the last count written until the next,
	// and an admission deletes the rows of every process that is no member, so a count a crash
	// left behind is cleared rather than replayed.
	"docs.Service.releaseConditionalEdit": "writes the queue's own count after the edit, which no key marks",
	// The mention sender's give-back of a claim on a committed comment's delivery (mentionSender
	// .release): enqueue gives back the claim of a send the sender refused (it has stopped, or the
	// queue is full), and wait gives back the claims of sends never started at shutdown. Delivery
	// bookkeeping of that comment, which no key marks.
	"api.server.releaseMentionClaims": "gives back the claim of a mention send the sender refused or never started, which no key marks",
}

// keyedWriteOffence is one statement a keyed route's handler can reach that commits a write outside
// the transactions the commit mark hooks.
type keyedWriteOffence struct {
	at, function, why string
}

// keyedWriteGuard is what the guard reads off the graph: every guarded write route's handler
// (keyedRouteNames for the keyed layer's guard), and every function those handlers run while their
// commit step may be live (walk). The Legion fence's guard walks the daemon's routes through it
// too (TestNoDaemonRouteWritesOutsideAFencedTransaction), with stops and an allow-list of its own.
type keyedWriteGuard struct {
	graph   *lockGraph
	objects map[*lockFunction]*types.Func
	routes  map[string]*lockFunction
	reached map[*lockFunction]bool
	// stops are the functions the walk does not follow, and allowed the functions whose bare writes
	// it leaves, each with its reason: keyedWriteGuardStops and keyedWriteGuardAllowed for the
	// keyed layer's guard. stopped is each stop the walk met, so a guard can hold its list to the
	// stops it needs.
	stops, allowed map[string]string
	stopped        map[string]bool
	// poolStatements is every bare pool statement a keyed handler reaches, write or not, by the
	// function that makes it: the guard's proof that it sees them.
	poolStatements map[string]int
	// interfaceStatements is every statement a keyed handler reaches sent through an interface that
	// may hold a pool (interfaceStatement), on a pool or not, by the function that sends it.
	interfaceStatements map[string]int
	// carriers is every reached function that runs a statement whose SQL is one of its own
	// parameters, by that parameter's index: its callers name the SQL, and are read instead.
	carriers map[*types.Func]int
	// planted is SQL the self-test sends in place of a statement's own, by the statement's call, so
	// that the guard's own pass meets a statement it must refuse.
	planted map[*ast.CallExpr]ast.Expr
	// assigned is parameters the self-test has the guard read as assigned, by function and index,
	// so that its own pass meets SQL it must not follow to the callers.
	assigned map[*lockFunction]map[int]bool
	// writingCall matches a call of any SQL function the migrations define to write a row
	// (writingFunctions): a statement that selects one writes as an insert does.
	writingCall *regexp.Regexp
	// fenceWalk has the walk follow, beside each route's handler, the work a handler hands the
	// server's background tracker (detached), each route's Replay and the layers routeLayers puts
	// inside the Legion fence's check (fenceInnerLayers): the fence's guard does, since every
	// transaction a daemon's write opens must check the fence, where the keyed layer's mark is
	// spent once the handler's own transactions have committed.
	fenceWalk bool
}

// writingFunctions is every SQL function the module's migrations create whose body, as the latest
// migration to define it leaves it, writes a row - a write statement of its own, or a call of
// another such function - read from the migrations under root.
func writingFunctions(root string) ([]string, error) {
	paths, err := filepath.Glob(filepath.Join(root, "internal", "dispatch", "store", "migrations", "*.up.sql"))
	if err != nil {
		return nil, err
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("no migrations under %s", root)
	}
	slices.Sort(paths)
	bodies := map[string]string{}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		for _, definition := range sqlFunctionDefinition.FindAllStringSubmatch(string(data), -1) {
			bodies[strings.ToLower(definition[1])] = sqlWhitespace.ReplaceAllString(strings.ToLower(definition[2]), " ")
		}
	}
	writing := map[string]bool{}
	for changed := true; changed; {
		changed = false
		calls := writingCallOf(slices.Collect(maps.Keys(writing)))
		for name, body := range bodies {
			if !writing[name] && (writeStatement.MatchString(body) || (calls != nil && calls.MatchString(body))) {
				writing[name], changed = true, true
			}
		}
	}
	return slices.Sorted(maps.Keys(writing)), nil
}

// writingCallOf matches a call of any of functions, nil when there are none.
func writingCallOf(functions []string) *regexp.Regexp {
	if len(functions) == 0 {
		return nil
	}
	return regexp.MustCompile(`\b(?:` + strings.Join(functions, "|") + `)\s*\(`)
}

// TestEveryKeyedWriteCommitsInsideATransactionTheMarkHooks enforces what KEY_COMMITTED rests on
// (markRequestKeyCommitted): every write a keyed route makes (keyedMethod: a POST or a PATCH, and a
// PUT or a DELETE of a route the rules of /api/v2 bind, apiRoute.v2Bound, which leaves out the
// INFRA-979 tree's rows and the test hooks) commits in a transaction the shared pool opens, so the
// commit step marks the request's key committed with the write itself. A write made as a bare pool
// statement commits on its own and marks nothing; the process dying after it, before the answer is
// kept, leaves a key a repeat takes over, and the write is made twice.
//
// It reads each route's handler from the routes table and follows it through the copy-lock guard's
// graph (TestCopyLockComesBeforeEveryPendingRowAndEvent says how a call is resolved) through
// everything the handler runs while its commit step is live: its own calls, a go statement's, and
// the functions it hands a Go method (errgroup, WaitGroup) or anything else, since a handler that
// waits for them runs them inside its request. Only work handed to the server's background tracker
// (server.detached's Go, a duty.Work's) runs after the handler's commit step has stopped and is no
// write of the request's. In every function it reaches, a write statement - its SQL read as the
// other static guards read it, through the caller that names it when the function takes it as a
// parameter, and a statement that calls a SQL function a migration defines to write counted as
// one - run on the shared pool itself or on any other pool or connection is refused, and so is a
// transaction begun on one of those others, which the commit step never joins, unless it is
// read-only. A statement sent through an interface that may hold a pool, such as queryer, is judged
// the same way on each keyed path where a pool, or a value the guard cannot place, reaches that
// interface (throughInterface); a transaction handed down to it runs it inside itself. A statement
// whose SQL it cannot read at all is refused too, since it cannot be told from a write.
// keyedWriteGuardStops and keyedWriteGuardAllowed name, with their reasons, what it leaves.
//
// A batch sent through such an interface (SendBatch) is outside the check: what a batch queues is
// often queued by a function the batch's sender is handed as a value, which the call graph does not
// resolve, so the guard could refuse it only blind, as it refuses a pool's own batch. The batches
// keyed paths send that way on the shared pool are reads: sendAskDetails (ask_rows.go:414),
// issueCoverage (coverage.go:121) and loadArtifactDetails (artifacts.go:2447).
// Reading the SQL a batch queues through a function-typed parameter, from the arguments its reached
// callers pass, would bring them in.
func TestEveryKeyedWriteCommitsInsideATransactionTheMarkHooks(t *testing.T) {
	t.Parallel()
	var offences []string
	for _, offence := range newKeyedWriteGuard(t).offences() {
		offences = append(offences, offence.at+" in "+offence.function+": "+offence.why)
	}
	slices.Sort(offences)
	offences = slices.Compact(offences)
	if len(offences) > 0 {
		t.Fatalf("a keyed write route reaches a write outside the transactions the commit mark hooks:\n\t%s\n"+
			"Make the write inside a transaction of the shared pool (s.begin, store.Pool.Begin): its commit "+
			"step marks the request's Idempotency-Key committed with the write, which is what answers a "+
			"repeat after a crash KEY_COMMITTED rather than making the write a second time.",
			strings.Join(offences, "\n\t"))
	}
}

// TestTheKeyedWriteGuardSeesWhatItGuards holds the guard to what it must see, so it cannot pass by
// seeing nothing: every keyed write route of the table, the writes behind the comment and send
// routes, the bare reads those handlers do make, the statement a caller names for a function that
// takes its SQL as a parameter, a statement sent through queryer on the pool and none sent on a
// transaction, the work a handler hands a Go method or starts with a go statement, and a select of
// a SQL function that writes.
func TestTheKeyedWriteGuardSeesWhatItGuards(t *testing.T) {
	t.Parallel()
	guard := newKeyedWriteGuard(t)
	guard.offences()
	var want []string
	for _, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
		if keyedMethod(route) {
			want = append(want, route.Method+" "+route.Pattern)
		}
	}
	for _, route := range want {
		if guard.routes[route] == nil {
			t.Errorf("the guard finds no handler for %s", route)
		}
	}
	if len(guard.routes) != len(want) {
		t.Errorf("the guard reads %d keyed routes, want the table's %d", len(guard.routes), len(want))
	}
	for _, function := range []string{
		"api.server.writeComment", "api.server.deliverResolvedCommentMention",
		"api.server.recordCommentDeliveryResolution", "api.server.createStoredMessage",
		"api.server.recordPendingMessageDelivery", "architecture.Importer.touch",
	} {
		if !guard.reaches(function) {
			t.Errorf("the guard does not follow a keyed handler to %s", function)
		}
	}
	if guard.poolStatements["api.server.messageDeliveryRoute"] == 0 {
		t.Errorf("the guard sees no bare pool statement in api.server.messageDeliveryRoute, which reads through one: %v",
			guard.poolStatements)
	}
	if guard.graph.named["docs.Service.documentRooms"] != nil && guard.reaches("docs.Service.documentRooms") {
		object := guard.objects[guard.graph.named["docs.Service.documentRooms"]]
		if _, carries := guard.carriers[object]; !carries {
			t.Error("the guard does not read docs.Service.documentRooms's SQL through its callers")
		}
	}
	checkInterfaceStatementControls(t, guard)
	// The broadcast's resolution reads each session in an errgroup's Go callback, and a document
	// room's failure is handled in a go statement: both are followed.
	for _, function := range []string{"api.server.resolveBroadcastSessions", "docs.Service.failRoomLocked"} {
		if !guard.reachesLiteralIn(function) {
			t.Errorf("the guard does not follow a keyed handler into the function %s runs on a goroutine of its own", function)
		}
	}
	for _, statement := range []string{
		"select embeddings_enqueue($1, $2, $3)",
		"select user_threads_record($1, $2, $3, $4, $5, $6, $7, $8, $9)",
		"with logged as (select delivery_change_log($1, null, null, null, null, null)) select 1 from logged",
	} {
		if !guard.writes(statement) {
			t.Errorf("the guard does not read %q, a select of a SQL function that writes, as a write", statement)
		}
	}
	if statement := "select search_text($1), title_lexemes($2)"; guard.writes(statement) {
		t.Errorf("the guard reads %q, a select of SQL functions that write nothing, as a write", statement)
	}
}

// TestTheKeyedWriteGuardFollowsAKeyedHandlerIntoTheMentionSendersLanes holds the guard to the
// mention sender's lane worker, which a keyed comment or delivery route starts through the sender's
// own duty.Work (queueLocked, unpark). Only the server's background tracker (server.detached) runs
// its work after the handler's commit step has ended, so the guard follows the Go of every other
// Work.
func TestTheKeyedWriteGuardFollowsAKeyedHandlerIntoTheMentionSendersLanes(t *testing.T) {
	t.Parallel()
	guard := newKeyedWriteGuard(t)
	guard.offences()
	if !guard.reaches("api.mentionSender.serve") {
		t.Error("the guard does not follow a keyed handler into the mention sender's lane worker " +
			"(api.mentionSender.serve): it skips every duty.Work's Go, not only server.detached's")
	}
}

// reachesLiteralIn reports whether the guard reaches a function literal declared in name.
func (g *keyedWriteGuard) reachesLiteralIn(name string) bool {
	for fn := range g.reached {
		if strings.HasPrefix(fn.name, "the function literal at ") && strings.HasSuffix(fn.name, " in "+name) {
			return true
		}
	}
	return false
}

// newKeyedWriteGuard is the keyed layer's guard: every keyed write route's handler, walked past
// keyedWriteGuardStops, its bare writes left where keyedWriteGuardAllowed names their function.
func newKeyedWriteGuard(t *testing.T) *keyedWriteGuard {
	t.Helper()
	return newWriteGuard(t, keyedRouteNames(), keyedWriteGuardStops, keyedWriteGuardAllowed, false)
}

// newWriteGuard walks the handler of every route named in routes ("<method> <pattern>", as the
// table mounts it) through the copy-lock guard's graph, past stops, and judges the bare writes it
// reaches but those of the functions allowed names; with fenceWalk, it walks what keyedWriteGuard's
// fenceWalk says too.
func newWriteGuard(t *testing.T, routes map[string]bool, stops, allowed map[string]string, fenceWalk bool) *keyedWriteGuard {
	t.Helper()
	graph := copyLockGraph(t)
	guard := &keyedWriteGuard{
		graph: graph, objects: map[*lockFunction]*types.Func{}, routes: map[string]*lockFunction{},
		reached: map[*lockFunction]bool{}, poolStatements: map[string]int{}, interfaceStatements: map[string]int{},
		carriers: map[*types.Func]int{}, stops: stops, allowed: allowed, stopped: map[string]bool{},
		fenceWalk: fenceWalk,
	}
	for object, fn := range graph.declared {
		guard.objects[fn] = object
	}
	writing, err := writingFunctions(graph.root)
	if err != nil {
		t.Fatalf("read the SQL functions the migrations define: %v", err)
	}
	guard.writingCall = writingCallOf(writing)
	for _, row := range tableRowsInSource(t, graph) {
		names := slices.DeleteFunc(slices.Clone(row.names), func(name string) bool { return !routes[name] })
		if len(names) == 0 {
			continue
		}
		for _, handler := range graph.functionValue(row.handler) {
			for _, name := range names {
				guard.routes[name] = handler
			}
			guard.walk(handler)
		}
		if fenceWalk && row.replay != nil {
			for _, replay := range guard.valueFunctions(row.replay) {
				guard.walk(replay)
			}
		}
	}
	if fenceWalk {
		for _, layer := range guard.fenceInnerLayers(t) {
			guard.walk(layer)
		}
	}
	return guard
}

// valueFunctions is the functions a value expr makes run when it is called: a function written in
// place or named, or, for a call that builds one (replayRecovered(s, s.replayComment)), the call's
// callee, each function handed to it and each function it returns.
func (g *keyedWriteGuard) valueFunctions(expr ast.Expr) []*lockFunction {
	if call, ok := ast.Unparen(expr).(*ast.CallExpr); ok {
		return append(g.callees(call), g.graph.returnedBy(call)...)
	}
	return g.graph.functionValue(expr)
}

// fenceInnerLayers is each layer routeLayers wraps a route's handler in inside the Legion fence's
// check (server.fenceDaemonWrites), read from routeLayers' own body, each assignment to its
// handler in the order it wraps them: each layer's constructor and the handler it returns.
// A layer runs for every route it wraps, so the walk judges it once for all of them.
func (g *keyedWriteGuard) fenceInnerLayers(t *testing.T) []*lockFunction {
	t.Helper()
	layers := g.graph.named["api.server.routeLayers"]
	if layers == nil {
		t.Fatal("the guard finds no api.server.routeLayers, whose layers inside the fence's check it walks")
	}
	var inner []*lockFunction
	reached := false
	ast.Inspect(layers.body, func(node ast.Node) bool {
		if reached {
			return false
		}
		assign, ok := node.(*ast.AssignStmt)
		if !ok || len(assign.Lhs) != 1 || len(assign.Rhs) != 1 {
			return true
		}
		if wrapped, ok := assign.Lhs[0].(*ast.Ident); !ok || wrapped.Name != "handler" {
			return true
		}
		call, ok := ast.Unparen(assign.Rhs[0]).(*ast.CallExpr)
		if !ok {
			return true
		}
		if _, object := g.graph.resolve(call.Fun); object != nil && object.Name() == "fenceDaemonWrites" {
			reached = true
			return false
		}
		// The layer's constructor and the handler it returns, but not the handler it is handed:
		// routeLayers' own variable, which holds every route's handler.
		constructor, _ := g.graph.resolve(call.Fun)
		inner = append(append(inner, constructor...), g.graph.returnedBy(call)...)
		return true
	})
	if !reached || len(inner) == 0 {
		t.Fatalf("the guard reads no layer inside the fence's check off api.server.routeLayers (reached the check %t, %d layers)", reached, len(inner))
	}
	return inner
}

// keyedRouteNames is the "<method> <pattern>" of every route register keys (keyedMethod), its test
// hooks in: what a guard over keyed writes reads. A row's mounts are judged one by one, since
// /api/v2 keys the PUT and the DELETE of a row outside the INFRA-979 tree that /api/v1 serves
// unkeyed.
func keyedRouteNames() map[string]bool {
	keyed := map[string]bool{}
	for _, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
		if keyedMethod(route) {
			keyed[route.Method+" "+route.Pattern] = true
		}
	}
	return keyed
}

// sourceRow is one row of the route table as its source declares it, for the guards that read
// what a row's handler runs from that handler's source: the "<method> <pattern>" of every route the
// server mounts it as, and the expression the row names its handler by.
type sourceRow struct {
	names   []string
	handler ast.Expr
	// replay is the row's Replay, how a repeat of its key is answered, nil where it has none.
	replay ast.Expr
}

// tableRowsInSource reads the table's routes from the source that declares them, since a handler
// read at run time is a function value and what these guards ask is what that function's source
// runs: each route file's routeDecl, whose method, pattern and handler fields name an http.Method
// constant, a pattern and a method expression of the server, and each routeRow, whose method,
// pattern and handler columns name an http.Method constant, a version-free pattern and a method
// of the server. A route is named by every route the server mounts it as, read off the table with
// its test hooks in: a route file at its pattern, a hook at its /api/v1 and its /api/v2/_test
// path, a routeRow at /api/v1 and /api/v2 where it is mounted there. Every route the table mounts
// is named by one route read here, so a declaration the read misses fails rather than leaving its
// route out.
func tableRowsInSource(t *testing.T, graph *lockGraph) []sourceRow {
	t.Helper()
	// Each mounted route, and whether it is the mount of a routeRow rather than a route file's, so
	// a routeRow is never named by a /api/v1 route at the same path (GET /api/v1 is a route file;
	// the routeRow of the index at /api/v2 writes no /api/v1 path).
	mounted := map[string]bool{}
	for _, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
		mounted[route.Method+" "+route.Pattern] = route.columns
	}
	// methodOf is the method an http.Method constant names; any other expression, such as the
	// declaration's own Method that v1Route copies into a routeRow, names no route.
	methodOf := func(expression ast.Expr) (string, bool) {
		method, ok := ast.Unparen(expression).(*ast.SelectorExpr)
		if !ok || !strings.HasPrefix(method.Sel.Name, "Method") {
			return "", false
		}
		if pkg, ok := method.X.(*ast.Ident); !ok || pkg.Name != "http" {
			return "", false
		}
		return strings.ToUpper(strings.TrimPrefix(method.Sel.Name, "Method")), true
	}
	var rows []sourceRow
	named := map[string]bool{}
	add := func(declaring, method string, handler, replay ast.Expr, columns bool, patterns ...string) {
		row := sourceRow{handler: handler, replay: replay}
		for _, pattern := range patterns {
			name := method + " " + pattern
			if isColumns, served := mounted[name]; served && isColumns == columns {
				row.names = append(row.names, name)
				named[name] = true
			}
		}
		if len(row.names) == 0 {
			t.Errorf("%s declares a %s route at %v that the server mounts at none of them", declaring, method, patterns)
			return
		}
		rows = append(rows, row)
	}
	for _, source := range graph.sources {
		if source.file.Name.Name != "api" || strings.HasSuffix(source.path, "_test.go") {
			continue
		}
		// declare reads one declaration, a routeDecl or a routeRow literal, kind naming which, and
		// adds the route it declares; a literal that names no http.Method constant declares none.
		declare := func(literal *ast.CompositeLit, kind string) {
			columns := map[string]ast.Expr{}
			for _, element := range literal.Elts {
				if pair, ok := element.(*ast.KeyValueExpr); ok {
					if key, ok := pair.Key.(*ast.Ident); ok {
						columns[key.Name] = pair.Value
					}
				}
			}
			if columns["Method"] == nil || columns["Pattern"] == nil || columns["Handler"] == nil {
				return
			}
			method, ok := methodOf(columns["Method"])
			if !ok {
				return
			}
			pattern, readable := literalText(columns["Pattern"], "api", graph.constants)
			if !readable {
				t.Errorf("%s holds a %s %s whose pattern the guard cannot read", source.path, method, kind)
				return
			}
			if kind == "routeRow" {
				add(source.path, method, columns["Handler"], columns["Replay"], true, "/api/v1"+pattern, "/api/v2"+pattern)
				return
			}
			patterns := []string{pattern}
			if hook, ok := columns["TestHook"].(*ast.Ident); ok && hook.Name == "true" {
				patterns = append(patterns, testHookV2Pattern(pattern))
			}
			add(source.path, method, columns["Handler"], columns["Replay"], false, patterns...)
		}
		ast.Inspect(source.file, func(node ast.Node) bool {
			literal, ok := node.(*ast.CompositeLit)
			if !ok {
				return true
			}
			switch kind := literal.Type.(type) {
			case *ast.Ident:
				if kind.Name != "routeDecl" && kind.Name != "routeRow" {
					return true
				}
				declare(literal, kind.Name)
				return false
			case *ast.ArrayType:
				// A []routeRow literal's rows leave their type out.
				if element, ok := kind.Elt.(*ast.Ident); !ok || element.Name != "routeRow" {
					return true
				}
				for _, row := range literal.Elts {
					if row, ok := row.(*ast.CompositeLit); ok && row.Type == nil {
						declare(row, "routeRow")
					}
				}
				return false
			}
			return true
		})
	}
	for _, name := range slices.Sorted(maps.Keys(mounted)) {
		if !named[name] {
			t.Errorf("the guard reads no declaration off the source for %s, which the table mounts", name)
		}
	}
	if len(rows) == 0 {
		t.Fatal("the guard reads no route off the source (route files, routeRows)")
	}
	return rows
}

// walk marks fn and everything it runs while its request's commit step is live reached, and, where
// the guard follows detached work, what it hands the server's background tracker.
func (g *keyedWriteGuard) walk(fn *lockFunction) {
	if fn == nil || g.reached[fn] {
		return
	}
	if _, stop := g.stops[fn.name]; stop {
		g.stopped[fn.name] = true
		return
	}
	g.reached[fn] = true
	for _, call := range ownCalls(fn) {
		if g.detached(call) && !g.fenceWalk {
			continue
		}
		for _, callee := range g.callees(call) {
			g.walk(callee)
		}
	}
}

// callees counts every function a call is handed, written in place or stored, whatever the call
// does with it. The copy-lock guard leaves out a function handed to a Go method or time.AfterFunc,
// whose locks are another goroutine's; but a handler that waits for its errgroup or WaitGroup runs
// that work inside its request, where a write commits while the mark is live. Only the background
// tracker's Go is presumed to run after the handler (detached), so a bare write anywhere else - a
// timer's callback included - is named, and moves into a transaction or onto that Go.
func (g *keyedWriteGuard) callees(call *ast.CallExpr) []*lockFunction {
	direct, _ := g.graph.resolve(call.Fun)
	callees := slices.Clone(direct)
	for _, argument := range call.Args {
		handed, _ := g.graph.resolve(argument)
		callees = append(callees, handed...)
	}
	return callees
}

// ownCalls is every call fn's own body makes, a go statement's included, but none inside a function
// literal, a function of its own that runs where it is called or passed.
func ownCalls(fn *lockFunction) []*ast.CallExpr {
	var calls []*ast.CallExpr
	ast.Inspect(fn.body, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.FuncLit:
			return false
		case *ast.CallExpr:
			calls = append(calls, n)
		}
		return true
	})
	return calls
}

// detached reports whether call hands its work to the server's background tracker (server.detached,
// through backgroundTracker's Go), which runs it on a goroutine of its own after the handler's
// commit step has ended: the one way a keyed handler starts work that is not the request's. The
// method is known by its receiver's type and package, not by its name alone, so the Go of an
// errgroup.Group a handler waits for, which runs inside its request, is still followed; and the Go
// must be that of the server's detached field, since every other duty.Work (the mention sender's
// lanes among them) runs work the guard follows as it follows a go statement.
func (g *keyedWriteGuard) detached(call *ast.CallExpr) bool {
	fn, receiver := g.method(call)
	if fn == nil || receiver != backgroundTracker || fn.Name() != "Go" {
		return false
	}
	return g.field(ast.Unparen(call.Fun).(*ast.SelectorExpr).X) == detachedField
}

func (g *keyedWriteGuard) reaches(name string) bool {
	fn := g.graph.named[name]
	return fn != nil && g.reached[fn]
}

// writes reports whether statement, lower-cased with its whitespace collapsed, writes a row: a write
// statement anywhere in it, or a call of a SQL function that writes one, which a select runs as
// surely as an insert.
func (g *keyedWriteGuard) writes(statement string) bool {
	return writeStatement.MatchString(statement) || (g.writingCall != nil && g.writingCall.MatchString(statement))
}

// offences reads every reached function's own bare pool statements, then the SQL each caller of a
// carrier names. A statement sent through an interface that may hold a pool is judged on each path
// that reaches it with one (throughInterface).
func (g *keyedWriteGuard) offences() []keyedWriteOffence {
	var offences []keyedWriteOffence
	refuse := func(fn *lockFunction, call ast.Node, why string) {
		if offence, refused := g.refused(fn, call, why); refused {
			offences = append(offences, offence)
		}
	}
	judge := func(fn *lockFunction, call ast.Node, sql ast.Expr, what string) {
		if offence, refused := g.judged(fn, call, sql, what); refused {
			offences = append(offences, offence)
		}
	}
	sites := g.callSites()
	for fn := range g.reached {
		for _, call := range ownCalls(fn) {
			if receiver, what := g.interfaceStatement(call); receiver != nil {
				g.interfaceStatements[fn.name]++
				for _, statement := range g.throughInterface(sites, fn, call, receiver, what) {
					judge(statement.fn, statement.at, statement.sql, statement.what)
				}
				continue
			}
			receiver, method := g.poolMethod(call)
			if receiver == "" {
				continue
			}
			what := receiver + "." + method
			switch method {
			case "Begin", "BeginTx", "BeginFunc":
				if receiver != sharedPool && !readOnly(call) {
					refuse(fn, call, "a transaction on "+receiver+", which the commit step never joins")
				}
			case "CopyFrom", "SendBatch":
				refuse(fn, call, what+" writes outside a transaction")
			case "Exec", "Query", "QueryRow":
				if len(call.Args) < 2 {
					continue
				}
				g.poolStatements[fn.name]++
				if index, carried := g.parameter(fn, call.Args[1]); carried && !g.reassigned(fn, index) {
					g.carriers[g.objects[fn]] = index
					continue
				}
				judge(fn, call, call.Args[1], what)
			}
		}
	}
	for fn := range g.reached {
		for _, call := range ownCalls(fn) {
			for _, callee := range g.graph.callees(call) {
				index, carries := g.carriers[g.objects[callee]]
				if carries && index < len(call.Args) {
					judge(fn, call, call.Args[index], "statement for "+callee.name)
				}
			}
		}
	}
	return offences
}

func (g *keyedWriteGuard) refused(fn *lockFunction, call ast.Node, why string) (keyedWriteOffence, bool) {
	if _, allowed := g.allowed[fn.name]; allowed {
		return keyedWriteOffence{}, false
	}
	return keyedWriteOffence{g.graph.line(fn.source, call), fn.name, why}, true
}

func (g *keyedWriteGuard) judged(fn *lockFunction, call ast.Node, sql ast.Expr, what string) (keyedWriteOffence, bool) {
	text, known := literalText(sql, fn.pkg, g.graph.constants)
	statement := sqlWhitespace.ReplaceAllString(strings.ToLower(text), " ")
	switch {
	case !known:
		return g.refused(fn, call, "a bare "+what+" whose SQL the guard cannot read, so cannot tell from a write: name it with a constant")
	case g.writes(statement):
		return g.refused(fn, call, "a bare write: "+statement)
	}
	return keyedWriteOffence{}, false
}

// parameter reports whether sql is one of fn's own parameters, and which.
func (g *keyedWriteGuard) parameter(fn *lockFunction, sql ast.Expr) (int, bool) {
	ident, ok := ast.Unparen(sql).(*ast.Ident)
	object := g.objects[fn]
	if !ok || object == nil {
		return 0, false
	}
	parameters := object.Signature().Params()
	for index := range parameters.Len() {
		if g.graph.info.Uses[ident] == parameters.At(index) {
			return index, true
		}
	}
	return 0, false
}

// readOnly reports whether a BeginTx call opens a read-only transaction, which Postgres refuses
// every write in.
func readOnly(call *ast.CallExpr) bool {
	read := false
	for _, argument := range call.Args {
		ast.Inspect(argument, func(node ast.Node) bool {
			if selector, ok := node.(*ast.SelectorExpr); ok && selector.Sel.Name == "ReadOnly" {
				read = true
			}
			return !read
		})
	}
	return read
}

// poolMethod is the receiver type and the method call names, when it is a method of one of
// poolStatementReceivers.
func (g *keyedWriteGuard) poolMethod(call *ast.CallExpr) (receiver, method string) {
	fn, receiver := g.method(call)
	if fn == nil || !poolStatementReceivers[receiver] {
		return "", ""
	}
	return receiver, fn.Name()
}

// method is the method call selects and its receiver's type, named by its package's path and the
// type's name (sharedPool's form), or nil when call selects no method of a named type.
func (g *keyedWriteGuard) method(call *ast.CallExpr) (*types.Func, string) {
	selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return nil, ""
	}
	selection, ok := g.graph.info.Selections[selector]
	if !ok {
		return nil, ""
	}
	fn, ok := selection.Obj().(*types.Func)
	if !ok || fn.Signature().Recv() == nil {
		return nil, ""
	}
	recv := fn.Signature().Recv().Type()
	if pointer, isPointer := recv.(*types.Pointer); isPointer {
		recv = pointer.Elem()
	}
	named, ok := recv.(*types.Named)
	if !ok || named.Obj().Pkg() == nil {
		return nil, ""
	}
	return fn, named.Obj().Pkg().Path() + "." + named.Obj().Name()
}

// field is the struct field expr selects, named by its struct's package path and type name and the
// field's name (detachedField's form), or "" when expr selects no field of a named struct.
func (g *keyedWriteGuard) field(expr ast.Expr) string {
	selector, ok := ast.Unparen(expr).(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	selection, ok := g.graph.info.Selections[selector]
	if !ok || selection.Kind() != types.FieldVal {
		return ""
	}
	recv := selection.Recv()
	if pointer, isPointer := recv.(*types.Pointer); isPointer {
		recv = pointer.Elem()
	}
	named, ok := recv.(*types.Named)
	if !ok || named.Obj().Pkg() == nil {
		return ""
	}
	return named.Obj().Pkg().Path() + "." + named.Obj().Name() + "." + selection.Obj().Name()
}
