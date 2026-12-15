//go:build !race

// The guard is static, as the copy-lock guard it shares a graph with: the race detector adds
// nothing to it.

package api

import (
	"fmt"
	"go/ast"
	"go/token"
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
	// The suggestions a write offered, recorded after that write's own transaction committed and
	// marked the key; a failure is only logged, and the write is never undone for it.
	"api.server.persistSuggestions": "records what a committed write offered, after that write marked its key",
	// The display tree of a text a committed write stored, written after that write's transaction
	// marked the key (api's storeDisplayTrees, docs' storeVersionTrees), and the trees a read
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
}

// keyedWriteOffence is one statement a keyed route's handler can reach that commits a write outside
// the transactions the commit mark hooks.
type keyedWriteOffence struct {
	at, function, why string
}

// keyedWriteGuard is what the guard reads off the graph: every keyed write route's handler
// (keyedRouteNames), and every function those handlers run while their commit step may be live
// (walk).
type keyedWriteGuard struct {
	graph   *lockGraph
	objects map[*lockFunction]*types.Func
	routes  map[string]*lockFunction
	reached map[*lockFunction]bool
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
	// A statement sent through an interface that may hold a pool is judged where a keyed path hands
	// that interface the pool, and nowhere a transaction reaches it. The keyed delivery writes hand
	// loadMessage the pool (acceptDeliveryAs, retryMessageDelivery), and every keyed path hands
	// writeNearCopyCheck a transaction (createIssueFrom's, writeNearCopyCheckApart's): with SQL the
	// guard cannot read planted in each statement both send through queryer, the guard's own pass
	// refuses each of loadMessage's and none of writeNearCopyCheck's.
	if guard.interfaceStatements["api.server.loadMessage"] == 0 {
		t.Errorf("the guard's own pass reads no statement api.server.loadMessage sends through queryer: %v", guard.interfaceStatements)
	}
	planted := newKeyedWriteGuard(t)
	planted.planted = map[*ast.CallExpr]ast.Expr{}
	plant := func(name string) []string {
		fn := planted.graph.named[name]
		if fn == nil || !planted.reached[fn] {
			t.Errorf("the guard does not reach %s", name)
			return nil
		}
		var lines []string
		for _, call := range ownCalls(fn) {
			if receiver, _ := planted.interfaceStatement(call); receiver != nil {
				planted.planted[call] = ast.NewIdent("unreadableStatement")
				lines = append(lines, planted.graph.line(fn.source, call))
			}
		}
		if len(lines) == 0 {
			t.Errorf("the guard reads no statement %s sends through an interface that may hold the pool", name)
		}
		return lines
	}
	loads, nears := plant("api.server.loadMessage"), plant("api.server.writeNearCopyCheck")
	unreadable := map[string]bool{}
	for _, offence := range planted.offences() {
		if strings.Contains(offence.why, "cannot read") {
			unreadable[offence.at] = true
		}
	}
	for _, line := range loads {
		if !unreadable[line] {
			t.Errorf("the guard's pass refuses no planted statement at %s, which api.server.loadMessage sends through queryer on the pool", line)
		}
	}
	for _, line := range nears {
		if unreadable[line] {
			t.Errorf("the guard's pass refuses the planted statement at %s, which api.server.writeNearCopyCheck sends through queryer on a transaction", line)
		}
	}
	// A receiver handed down runs the statement inside a transaction only where its type holds
	// Commit: neither the pool nor a struct that embeds it does.
	if begin := guard.objects[guard.graph.named["store.Pool.Begin"]]; begin == nil {
		t.Error("the guard reads no store.Pool.Begin, whose types the receiver control takes")
	} else {
		pool, tx := begin.Signature().Recv().Type(), begin.Signature().Results().At(0).Type()
		wrapper := types.NewPointer(types.NewNamed(types.NewTypeName(token.NoPos, nil, "poolWrapper", nil),
			types.NewStruct([]*types.Var{types.NewField(token.NoPos, nil, "Pool", pool, true)}, nil), nil))
		if !runsInside(tx) {
			t.Errorf("the guard does not take %s, a transaction, as running a statement inside itself", tx)
		}
		for _, bare := range []types.Type{pool, wrapper} {
			if runsInside(bare) {
				t.Errorf("the guard takes %s as running a statement inside a transaction", bare)
			}
		}
	}
	// A parameter a function assigns no longer holds what its caller passed, so neither a receiver
	// nor SQL is followed through it: recordNearCopyRefusal assigns its ctx, and loadMessage assigns
	// none of its parameters.
	for _, parameter := range []struct {
		function string
		index    int
		assigned bool
	}{{"api.server.recordNearCopyRefusal", 0, true}, {"api.server.loadMessage", 1, false}} {
		fn := guard.graph.named[parameter.function]
		if fn == nil {
			t.Errorf("the guard reads no %s, which the reassignment control takes", parameter.function)
			continue
		}
		if got := guard.reassigned(fn, parameter.index); got != parameter.assigned {
			t.Errorf("the guard reads %s's parameter %d as assigned %t, want %t", parameter.function, parameter.index, got, parameter.assigned)
		}
	}
	// SQL a function receives as a parameter is read from its callers, and judged where it is sent
	// once a function on the way assigns that parameter, in the guard's own pass. The control takes a
	// reached function that sends through queryer on one of its parameters, with a reached caller that
	// hands it the pool and passes another of its parameters from a parameter of its own, and plants
	// that other parameter as the SQL of each such statement. Unassigned, the statements are refused
	// only upstream of the function and of that caller; with the function's parameter read as
	// assigned, at the function's sends; with the caller's, at the caller's call.
	// docs.Service.documentRooms's bare pool statement, with its SQL parameter read as assigned, is
	// refused where it is sent rather than read from its callers.
	t.Run("SQL a function assigns is not followed to its callers", func(t *testing.T) {
		rooms := guard.graph.named["docs.Service.documentRooms"]
		if rooms == nil || !guard.reached[rooms] {
			t.Fatal("the guard does not reach docs.Service.documentRooms, which the forwarding control takes")
		}
		roomsIndex, carries := guard.carriers[guard.objects[rooms]]
		if !carries {
			t.Fatal("the guard reads no SQL parameter of docs.Service.documentRooms, which the forwarding control takes")
		}
		sites := guard.callSites()
		var (
			sender       *lockFunction
			sends        []*ast.CallExpr
			sql          *ast.Ident
			sqlIndex     int
			through      callSite
			throughIndex int
		)
		reached := slices.SortedFunc(maps.Keys(guard.reached), func(a, b *lockFunction) int { return strings.Compare(a.name, b.name) })
	search:
		for _, fn := range reached {
			object := guard.objects[fn]
			if object == nil || fn.body == nil {
				continue
			}
			receiverIndex := -1
			var calls []*ast.CallExpr
			for _, call := range ownCalls(fn) {
				receiver, _ := guard.interfaceStatement(call)
				if receiver == nil {
					continue
				}
				if index, held := guard.parameter(fn, receiver); held && !guard.reassigned(fn, index) && (receiverIndex < 0 || index == receiverIndex) {
					receiverIndex, calls = index, append(calls, call)
				}
			}
			if receiverIndex < 0 {
				continue
			}
			params := object.Signature().Params()
			for p := range params.Len() {
				if p == receiverIndex || guard.reassigned(fn, p) {
					continue
				}
				var ident *ast.Ident
				ast.Inspect(fn.body, func(node ast.Node) bool {
					if id, ok := node.(*ast.Ident); ok && guard.graph.info.Uses[id] == params.At(p) {
						ident = id
					}
					return ident == nil
				})
				if ident == nil {
					continue
				}
				for _, site := range sites[fn] {
					if len(site.call.Args) != params.Len() || len(sites[site.fn]) == 0 {
						continue
					}
					if typ := guard.staticType(site.call.Args[receiverIndex]); typ == nil || runsInside(typ) || mayHoldPool(typ) {
						continue
					}
					if index, held := guard.parameter(site.fn, site.call.Args[p]); held && !guard.reassigned(site.fn, index) {
						sender, sends, sql, sqlIndex, through, throughIndex = fn, calls, ident, p, site, index
						break search
					}
				}
			}
		}
		if sender == nil {
			t.Fatal("the forwarding control finds no reached function that sends through queryer on a parameter, with a reached caller that hands it the pool and passes it a parameter of its own")
		}
		throughLine := guard.graph.line(through.fn.source, through.call)
		var lines []string
		for _, call := range sends {
			lines = append(lines, guard.graph.line(sender.source, call))
		}
		run := func(assigned map[*lockFunction]map[int]bool) []keyedWriteOffence {
			g := newKeyedWriteGuard(t)
			g.planted, g.assigned = map[*ast.CallExpr]ast.Expr{}, assigned
			for _, call := range sends {
				g.planted[call] = sql
			}
			return g.offences()
		}
		refusedAt := func(offences []keyedWriteOffence, line string) bool {
			return slices.ContainsFunc(offences, func(offence keyedWriteOffence) bool { return offence.at == line })
		}
		atSends := func(offences []keyedWriteOffence) bool {
			return slices.ContainsFunc(lines, func(line string) bool { return refusedAt(offences, line) })
		}
		atRooms := func(offences []keyedWriteOffence) bool {
			return slices.ContainsFunc(offences, func(offence keyedWriteOffence) bool { return offence.function == rooms.name })
		}
		offences := run(nil)
		upstream := slices.ContainsFunc(offences, func(offence keyedWriteOffence) bool {
			return strings.HasPrefix(offence.why, "a bare statement for ") && offence.at != throughLine && !slices.Contains(lines, offence.at)
		})
		if !upstream || atSends(offences) || refusedAt(offences, throughLine) || atRooms(offences) {
			t.Errorf("with %s's parameter %d planted as its SQL and nothing assigned, the guard's pass refuses: %v; want it refused only upstream of %s and of %s (%s)",
				sender.name, sqlIndex, offences, sender.name, through.fn.name, throughLine)
		}
		offences = run(map[*lockFunction]map[int]bool{sender: {sqlIndex: true}, rooms: {roomsIndex: true}})
		if !atSends(offences) || !atRooms(offences) {
			t.Errorf("with %s's parameter %d and %s's SQL parameter read as assigned, the guard's pass refuses: %v; want %s's planted statements where it sends them, and %s's",
				sender.name, sqlIndex, rooms.name, offences, sender.name, rooms.name)
		}
		offences = run(map[*lockFunction]map[int]bool{through.fn: {throughIndex: true}})
		if !refusedAt(offences, throughLine) {
			t.Errorf("with %s's parameter %d read as assigned, the guard's pass refuses: %v; want %s's planted statement at %s's call, %s",
				through.fn.name, throughIndex, offences, sender.name, through.fn.name, throughLine)
		}
	})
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

func newKeyedWriteGuard(t *testing.T) *keyedWriteGuard {
	t.Helper()
	graph := copyLockGraph(t)
	guard := &keyedWriteGuard{
		graph: graph, objects: map[*lockFunction]*types.Func{}, routes: map[string]*lockFunction{},
		reached: map[*lockFunction]bool{}, poolStatements: map[string]int{}, interfaceStatements: map[string]int{},
		carriers: map[*types.Func]int{},
	}
	for object, fn := range graph.declared {
		guard.objects[fn] = object
	}
	writing, err := writingFunctions(graph.root)
	if err != nil {
		t.Fatalf("read the SQL functions the migrations define: %v", err)
	}
	guard.writingCall = writingCallOf(writing)
	keyed := keyedRouteNames()
	for _, row := range tableRowsInSource(t, graph) {
		names := slices.DeleteFunc(slices.Clone(row.names), func(name string) bool { return !keyed[name] })
		if len(names) == 0 {
			continue
		}
		for _, handler := range graph.functionValue(row.handler) {
			for _, name := range names {
				guard.routes[name] = handler
			}
			guard.walk(handler)
		}
	}
	return guard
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
	add := func(declaring, method string, handler ast.Expr, columns bool, patterns ...string) {
		row := sourceRow{handler: handler}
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
				add(source.path, method, columns["Handler"], true, "/api/v1"+pattern, "/api/v2"+pattern)
				return
			}
			patterns := []string{pattern}
			if hook, ok := columns["TestHook"].(*ast.Ident); ok && hook.Name == "true" {
				patterns = append(patterns, testHookV2Pattern(pattern))
			}
			add(source.path, method, columns["Handler"], false, patterns...)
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

// walk marks fn and everything it runs while its request's commit step is live reached.
func (g *keyedWriteGuard) walk(fn *lockFunction) {
	if fn == nil || g.reached[fn] {
		return
	}
	if _, stop := keyedWriteGuardStops[fn.name]; stop {
		return
	}
	g.reached[fn] = true
	for _, call := range ownCalls(fn) {
		if g.detached(call) {
			continue
		}
		for _, callee := range g.callees(call) {
			g.walk(callee)
		}
	}
}

// callees is what call runs while the handler's commit step may be live: what the copy-lock graph
// says it runs on its caller's goroutine, and every function it is passed, whatever it does with
// it. The copy-lock guard leaves out a function handed to a Go method or time.AfterFunc, whose
// locks are another goroutine's; but a handler that waits for its errgroup or WaitGroup runs that
// work inside its request, where a write commits while the mark is live. Only the background
// tracker's Go is presumed to run after the handler (detached), so a bare write anywhere else - a
// timer's callback included - is named, and moves into a transaction or onto that Go.
func (g *keyedWriteGuard) callees(call *ast.CallExpr) []*lockFunction {
	return g.graph.calleesAndPassed(call)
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
	if _, allowed := keyedWriteGuardAllowed[fn.name]; allowed {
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

// statementMethods are the methods that send one statement whose SQL is their second argument.
var statementMethods = map[string]bool{"Exec": true, "Query": true, "QueryRow": true}

// interfaceStatement is the value call sends a statement on and the statement's kind, where call
// is a statement method of an interface that may hold a bare pool (mayHoldPool), and nil for any
// other call: a pool's own statements are poolMethod's, and a transaction's are inside it.
func (g *keyedWriteGuard) interfaceStatement(call *ast.CallExpr) (ast.Expr, string) {
	selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok || len(call.Args) < 2 {
		return nil, ""
	}
	selection, ok := g.graph.info.Selections[selector]
	if !ok || selection.Kind() != types.MethodVal || !mayHoldPool(selection.Recv()) {
		return nil, ""
	}
	method, ok := selection.Obj().(*types.Func)
	if !ok || !statementMethods[method.Name()] {
		return nil, ""
	}
	parameters := method.Signature().Params()
	if parameters.Len() < 2 || !types.Identical(parameters.At(1).Type(), types.Typ[types.String]) {
		return nil, ""
	}
	return selector.X, types.TypeString(selection.Recv(), nil) + "." + method.Name()
}

func mayHoldPool(t types.Type) bool {
	return types.IsInterface(t) && !runsInside(t)
}

// runsInside reports whether a value of type t, handed down as the receiver of a statement, runs
// the statement inside a transaction: t holds Commit, as pgx.Tx does and neither a pool nor a type
// that wraps one does.
func runsInside(t types.Type) bool {
	commit, _, _ := types.LookupFieldOrMethod(t, true, nil, "Commit")
	return commit != nil
}

func (g *keyedWriteGuard) staticType(expr ast.Expr) types.Type {
	switch e := ast.Unparen(expr).(type) {
	case *ast.Ident:
		if variable, ok := g.graph.info.Uses[e].(*types.Var); ok {
			return variable.Type()
		}
	case *ast.SelectorExpr:
		if selection, ok := g.graph.info.Selections[e]; ok {
			if selection.Kind() == types.FieldVal {
				return selection.Type()
			}
			return nil
		}
		if variable, ok := g.graph.info.Uses[e.Sel].(*types.Var); ok {
			return variable.Type()
		}
	}
	return nil
}

type callSite struct {
	fn   *lockFunction
	call *ast.CallExpr
}

// callSites is every call a reached function makes, by each body it runs as the function it names
// (called), so each call's arguments are that body's parameters.
func (g *keyedWriteGuard) callSites() map[*lockFunction][]callSite {
	sites := map[*lockFunction][]callSite{}
	for fn := range g.reached {
		for _, call := range ownCalls(fn) {
			for _, callee := range g.called(call) {
				sites[callee] = append(sites[callee], callSite{fn, call})
			}
		}
	}
	return sites
}

// called is the bodies call runs as the function it names: a function or a method, through an
// interface every implementation of it, and the functions a variable or a field it names stores.
// A function call only passes as an argument is none of them: call's arguments are not its own.
func (g *keyedWriteGuard) called(call *ast.CallExpr) []*lockFunction {
	fun := ast.Unparen(call.Fun)
	switch generic := fun.(type) {
	case *ast.IndexExpr:
		fun = generic.X
	case *ast.IndexListExpr:
		fun = generic.X
	}
	if functions := g.graph.functionValue(fun); len(functions) > 0 {
		return functions
	}
	var named types.Object
	switch f := fun.(type) {
	case *ast.Ident:
		named = g.graph.info.Uses[f]
	case *ast.SelectorExpr:
		if selection, ok := g.graph.info.Selections[f]; ok {
			named = selection.Obj()
		} else {
			named = g.graph.info.Uses[f.Sel]
		}
	}
	if variable, ok := named.(*types.Var); ok {
		return g.graph.stored[variable.Origin()]
	}
	return nil
}

type judgment struct {
	fn   *lockFunction
	at   ast.Node
	sql  ast.Expr
	what string
}

// throughInterface is each bare statement the statement call sends in fn on receiver - a value of
// an interface that may hold a bare pool (interfaceStatement), what its kind - is on a keyed path.
// A receiver that is one of fn's own parameters, and one fn never assigns (reassigned), is followed
// up each reached call of fn (callSites). There a value whose type runs the statement inside a
// transaction (runsInside) leaves that path nothing to judge; an interface value the caller holds as
// such a parameter of its own is followed further; and any other value - a pool, a type that may
// wrap one, a field, a local, a call's result, the parameter of a function no reached call names -
// may be the pool, so the statement is bare there. SQL that is one of fn's own parameters, and one
// fn never assigns, is read, as a carrier's is (keyedWriteGuard.carriers), from the argument the
// caller on that path names, and from that caller's callers where it is such a parameter in turn;
// SQL in a parameter its function assigns is judged where it is sent, so it reads as unreadable.
func (g *keyedWriteGuard) throughInterface(sites map[*lockFunction][]callSite, fn *lockFunction, call *ast.CallExpr, receiver ast.Expr, what string) []judgment {
	// sent is the statement as one path names it so far, and carried the parameter of its
	// function that holds its SQL, -1 where the SQL is read where it is written.
	type sent struct {
		judgment
		carried int
	}
	type path struct {
		fn       *lockFunction
		receiver int
		sent
	}
	named := func(site callSite, statement sent) sent {
		sql := site.call.Args[statement.carried]
		moved := sent{judgment{site.fn, site.call, sql, "statement for " + statement.fn.name}, -1}
		if index, carried := g.parameter(site.fn, sql); carried && !g.reassigned(site.fn, index) {
			moved.carried = index
		}
		return moved
	}
	var judged []judgment
	followed := map[sent]bool{}
	var bare func(statement sent)
	bare = func(statement sent) {
		callers := sites[statement.fn]
		if statement.carried < 0 || len(callers) == 0 {
			judged = append(judged, statement.judgment)
			return
		}
		if followed[statement] {
			return
		}
		followed[statement] = true
		for _, site := range callers {
			if statement.carried < len(site.call.Args) {
				bare(named(site, statement))
			}
		}
	}
	sql := call.Args[1]
	if planted, ok := g.planted[call]; ok {
		sql = planted
	}
	start := sent{judgment{fn, call, sql, what}, -1}
	if index, carried := g.parameter(fn, sql); carried && !g.reassigned(fn, index) {
		start.carried = index
	}
	index, held := g.parameter(fn, receiver)
	if !held || g.reassigned(fn, index) {
		bare(start)
		return judged
	}
	queue := []path{{fn, index, start}}
	seen := map[path]bool{}
	for len(queue) > 0 {
		next := queue[0]
		queue = queue[1:]
		if seen[next] {
			continue
		}
		seen[next] = true
		callers := sites[next.fn]
		if len(callers) == 0 {
			bare(next.sent)
			continue
		}
		for _, site := range callers {
			if next.receiver >= len(site.call.Args) {
				continue
			}
			statement := next.sent
			if statement.carried >= 0 && statement.carried < len(site.call.Args) {
				statement = named(site, statement)
			}
			value := site.call.Args[next.receiver]
			typ := g.staticType(value)
			switch {
			case typ != nil && runsInside(typ):
				continue
			case typ != nil && mayHoldPool(typ):
				if index, held := g.parameter(site.fn, value); held && !g.reassigned(site.fn, index) {
					queue = append(queue, path{site.fn, index, statement})
					continue
				}
			}
			bare(statement)
		}
	}
	return judged
}

// reassigned reports whether fn's body assigns its parameter at index, or takes its address: a
// statement sent on it there may not go on the value fn's caller passed.
func (g *keyedWriteGuard) reassigned(fn *lockFunction, index int) bool {
	if g.assigned[fn][index] {
		return true
	}
	object := g.objects[fn]
	if object == nil || fn.body == nil {
		return true
	}
	parameter := object.Signature().Params().At(index)
	names := func(expr ast.Expr) bool {
		ident, ok := ast.Unparen(expr).(*ast.Ident)
		return ok && g.graph.info.Uses[ident] == parameter
	}
	found := false
	ast.Inspect(fn.body, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.AssignStmt:
			found = found || slices.ContainsFunc(n.Lhs, names)
		case *ast.RangeStmt:
			found = found || n.Tok == token.ASSIGN && (n.Key != nil && names(n.Key) || n.Value != nil && names(n.Value))
		case *ast.UnaryExpr:
			found = found || n.Op == token.AND && names(n.X)
		}
		return !found
	})
	return found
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
