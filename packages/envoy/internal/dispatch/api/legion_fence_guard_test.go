//go:build !race

// The guard is static, as keyed_write_guard_test.go's is: it reads the module's source, so the
// race detector adds nothing to it.

package api

//ci:reads packages/envoy/**/*.go !**/*_test.go `packages/envoy/internal/dispatch/api/module_source_test.go#scanModuleSources` walks packages/envoy (infra, testdata and all) and parses every .go file it finds but the test files, for `packages/envoy/internal/dispatch/api/legion_fence_guard_test.go#TestOnlyTheRaiseWritesTheFence`, which reads each statement of them that writes legion_fences

import (
	"go/ast"
	"maps"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The one writer of legion_fences (only the raise moves a fence): the function legion.RaiseFence,
// in the file that declares it.
const (
	fenceWriterFile     = "internal/dispatch/legion/fence.go"
	fenceWriterPackage  = "legion"
	fenceWriterFunction = "RaiseFence"
)

// fenceTable names legion_fences in a statement as the scan reads it, lower-cased: bare, after a
// schema, or quoted.
var fenceTable = regexp.MustCompile(`\blegion_fences\b`)

// TestOnlyTheRaiseWritesTheFence reads every statement of the module as the other static guards
// read one (sqlStatementsByFunction over the module's non-test Go files, moduleSources, its
// constants in place), and every statement that
// writeStatement matches and that names legion_fences must be in legion.RaiseFence: in its own
// body, or a package-level value of fence.go that its body names (its raiseWrite). Every one found
// is logged with where it is. A test writes the fence directly on purpose, to seed a state, so test
// sources are outside the scan, and the migrations, SQL files the scan does not read, are outside
// it, as TestOnlyQueueReviewWritesReviews leaves them. The scan must see RaiseFence's own write, or
// it would pass by seeing nothing.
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
	// A constant's declaration reads as its statement twice, by its name and by its value.
	slices.Sort(found)
	for _, site := range slices.Compact(found) {
		t.Logf("a write of legion_fences where it may be: %s", site)
	}
	slices.Sort(offences)
	offences = slices.Compact(offences)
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

// fenceGuardStops are the functions TestNoDaemonRouteWritesOutsideAFencedTransaction does not
// follow from a daemon route's handler, Replay or inner layer, each with the reason what it runs
// is no write of the daemon's that the fence must check; beside them the guard leaves the shared
// pool's own statement methods, which it judges at their call sites as the keyed layer's guard
// does (keyedWriteGuardStops' store.Pool entries).
var fenceGuardStops = map[string]string{
	// Resolving the caller writes the credential's and the person's own bookkeeping (a personal
	// token's last use, a sign-in's person and session rows). A daemon's broker token is resolved
	// before the fence's first check reads it (decideBrokerToken, legionDaemonProject), and what
	// the resolution writes is the caller's, not the write's (the caller's own bookkeeping, such as
	// a spent proof of a broker token, is not the write's).
	"api.server.optionalActor": "the caller's own bookkeeping, resolved before the fence's first check",
	// A document's version at a cut, read in one batch that the store sends at a cut in a
	// read-only transaction of its own (store.Pool.SendBatch), which refuses every write.
	"api.server.versionAtTheCut": "reads at a cut, in a read-only transaction",
	// The delivery tables' attribution reads, whose SQL the Attributor builds once when it is made
	// (attributionCandidatesQuery, headAttributedQuery): each is a select.
	"delivery.Attributor.resolveAttributionCandidates": "reads a pull request's attribution candidates with a select",
	"delivery.Attributor.HeadAttributedTo":             "reads whether a head is the issue's pull request's with a select",
	// The blocks the replies a replay answers with name, read with one select whose tables the item
	// kind names (refs.ReplyBlocks builds it from kind.tables()).
	"refs.ReplyBlocks": "reads the blocks replies name with a select built from the item kind's tables",
}

// fenceGuardAllowed are the functions whose bare writes of the store's pool a daemon route may
// make outside a transaction, or that make the context of a transaction from no request
// (fenceContexts), each with the reason it is no change of the write's own that a raise must order
// (what can follow a raise is not the write's own change: the display trees of a text a committed
// write stored, sent outside a transaction).
var fenceGuardAllowed = map[string]string{
	// The display trees of a text a committed write stored, written after that write's fenced
	// transaction committed (api's storeDisplayTrees), and the trees a read made for itself,
	// written after its answer (api's displayTreeReader): the reading of a text, keyed by the text
	// itself and inserted `on conflict do nothing`, so a row never written costs a reader one
	// markdown parse; a failure is only logged, and no write is undone for it.
	"texttrees.Table.StoreModeTrees": "the display trees of a text a committed write stored, after its fenced commit",
	// This process's count of a document's queued conditional edits, written again as an edit leaves
	// the queue: the queue's own bookkeeping, never the daemon's change, and a failure is only
	// logged (keyedWriteGuardAllowed says the same for the key).
	"docs.Service.releaseConditionalEdit": "the conditional-edit queue's own count, as an edit leaves it",
	// The functions below make the context of a transaction from no request, each for work that is
	// no change of a daemon's write.
	//
	// A project's search term statistics, refreshed on the server's lifetime once for every check of
	// the project that asks at once (singleflight): the server's own statistics of what the project
	// holds, which a write's own change does not wait for.
	"api.server.ensureSearchTermStats": "the project's search term statistics, refreshed once for every check that asks",
	// The close of a room whose issue closed, or whose document was deleted, after an append the
	// gate refused changed nothing: the room's own state (its last actor, its closed mark, its
	// removal), on a context of its own since the room must close whatever the request does.
	"docs.Service.refuseClosedIssueAppend":     "closes a closed issue's room after a refused append that changed nothing",
	"docs.Service.refuseDeletedDocumentAppend": "removes a deleted document's room after a refused append that changed nothing",
	// A timer's settlement of a room: it saves a version of the updates the room has stored, each
	// committed by a transaction of its own write, a daemon's under the fence's step, so it adds no
	// change of a daemon's write that its fence check did not pass.
	"docs.Service.settleRoom": "a timer's settlement: each update it saves was committed by a fenced write of its own",
	// The claim of a comment's queued mention delivery, which a keyed repeat of a comment POST makes
	// in its Replay (replayComment): delivery bookkeeping that completes a write that was fenced and
	// committed, by a repeat that passed the fence's first check itself.
	"api.server.claimQueuedMention": "delivery bookkeeping completing a comment a fenced write committed, on a repeat that passed the first check",
	// The mention sender, which delivers the mention attempts a fenced transaction committed (a
	// comment's, or a retry's on POST /comments/{id}/deliveries): each lane's transactions run on
	// the sender's own context (mentionSender.serve hands m.ctx to its send, sendCommentMention),
	// and enqueue, after that commit, gives back the claim of a send the sender refused through
	// its release (releaseMentionClaims). A raise after that commit leaves the attempt, which is
	// still owed.
	"api.mentionSender.serve":         "the lane's context, delivering mention attempts a fenced write committed",
	"api.server.releaseMentionClaims": "delivery bookkeeping: the give-back of a refused send's claim on a committed attempt",
	// The keyed layer's own record of a request's key, a layer inside the fence's check: claimed
	// before the handler, renewed while it runs, settled or released once it has answered. The
	// write's own change and the key's commit mark commit in the handler's fenced transaction; a
	// write refused there must still settle or release its key, or the key would stay leased.
	"api.server.claimRequestKey":   "the keyed layer's claim of the request's key, before the handler's fenced transaction",
	"api.server.renewRequestKey":   "the keyed layer's renewal of the request's key's lease while the handler runs",
	"api.server.settleRequestKey":  "the keyed layer's stored answer of the request's key, after the handler answered",
	"api.server.releaseRequestKey": "the keyed layer's release of the request's key, which a refused write must still make",
}

// daemonWriteRoutes is every write route of routes that a Legion daemon's write reaches the fence's
// wrapper on, as TestEveryWriteRouteIsBehindTheFence walks them: each that is not a GET, but the
// raise rows, whose one write is the fence's own, and the rows an outer layer refuses a daemon's
// credential first (fenceOuterRefusal).
func daemonWriteRoutes(routes []apiRoute) map[string]bool {
	daemon := map[string]bool{}
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		if route.Method != http.MethodGet && !slices.Contains(fenceRaiseRoutes, name) && fenceOuterRefusal(route) == "" {
			daemon[name] = true
		}
	}
	return daemon
}

// TestNoDaemonRouteWritesOutsideAFencedTransaction holds what the fence's second check rests on:
// the Legion fence's step runs in each transaction the shared pool opens for a daemon's write
// (store.WithFenceStep), a statement sent on the pool outside a transaction commits on its own and
// runs no step, and neither does a transaction begun on a context that is not the request's, so
// either could commit a deposed daemon's write after a raise returned. It walks the handler of each
// write route a daemon's credential reaches the fence's wrapper on (daemonWriteRoutes), the routes
// the daemon's client calls among them, keyed or not, with the keyed layer's walker (newWriteGuard:
// TestEveryKeyedWriteCommitsInsideATransactionTheMarkHooks says how it follows a handler and what
// it refuses), into the work a handler hands the server's background tracker, which runs on for
// the same write, into the Replay a route's declaration names, which answers a repeat that passed
// the first check, and into each layer routeLayers puts inside the fence's check
// (fenceInnerLayers). It refuses every bare write it reaches, of the shared pool or of any other
// pool or connection (a batch or a copy whatever it holds), every transaction another pool's own
// Begin, BeginTx or BeginFunc method opens, but a read-only one, and every transaction of the
// shared pool begun on a context that is not the request's (fenceContexts), but those
// fenceGuardStops and fenceGuardAllowed name with their reasons. It must see each route's handler
// and the writes behind them, or it would pass by seeing nothing.
//
// Its known limits, through none of which anyone has shown a write:
//
//   - A function a call returns that is handed straight to another call is no callee of that call
//     (keyedWriteGuard.callees): of a Replay built that way, such as
//     replayKeptOrRecovered(s, s.replayUpload(...)), the walk reaches replayKeptOrRecovered but not
//     what replayUpload returns. Such a function is followed only where the called function, or
//     one it hands the parameter on to, stores it in a struct field (addHanded).
//   - A variable or a field holds a function written in place, a named one, one a call returns, and
//     a field also one addHanded fills, but a function copied from another variable or field is
//     lost: a call through, or a call handed, a variable that a field or another variable fills is
//     not followed (refs' load := registry[kind].load; in f := m.release; run(f) the walk reaches
//     run but not what f holds); a field written from another field, or from a variable that is no
//     parameter of a declared function, holds nothing; a multi-value assignment (acquired, err :=
//     ...) fills nothing; a function returned through a variable is lost to returnedBy; and a
//     parameter handed a field, or a variable that is no parameter of a declared function, fills
//     nothing in addHanded.
//   - addHanded follows only a declared function called by name, not one called through a
//     function value, and for an interface method it reads the interface's own parameters, not an
//     implementation's.
//   - A function returned more than three calls deep (lockGraph.returnedBy).
//   - A Replay is a root of the walk only where a route's declaration literal names one. Through
//     the keyed layer the walk also reaches route.replay's in-place function (replayRecovered's
//     closure, not the function handed to it) and what a row's KeyedFor calls (the status
//     change's keyedRoute). So a Replay function keyedReplays hands replayRecovered for a /api/v1
//     route file, and the uploads' Replay keyedReplays holds in a variable, are followed only where
//     a declaration literal names the same function; no Reread is followed, since
//     keyedRoute.reread is written only from routeRow.Reread.
//   - For a field, the context rule reads only the writers the walk reached, so an unreached
//     function that fills it from another context goes unseen.
//   - The graph's type information holds no type of an expression that is not a name or a
//     selector, so the context rule cannot tell a context handed as an index, a type assertion, a
//     dereference or a call through a function value, and such an argument leaves the parameter
//     counted as the request's, and a pool handed to pgx's BeginFunc or BeginTxFunc in one of
//     those forms leaves its transaction unchecked (beginsOnSharedPool); and for a call whose
//     callee is no declared function with a body in the module (another module's, package
//     context's, or any call through a function value, even one lockGraph.stored resolves), it
//     takes the result to come from the call's first context argument.
//   - A root that fenceGuardAllowed does not name, behind an allowed root the context rule finds
//     first among a field's writers, a call's bodies or a variable's assignments (a request context
//     gives none and never ends that search).
//   - A transaction or batch begun through an interface rather than store.Pool or pgx's BeginFunc
//     and BeginTxFunc.
//   - pgx's BeginFunc or BeginTxFunc function handed a pool other than store.Pool, which neither
//     check refuses.
//   - SQL that neither writeStatement's pattern nor writingCall reads as a write.
func TestNoDaemonRouteWritesOutsideAFencedTransaction(t *testing.T) {
	t.Parallel()
	routes := (&server{deps: Deps{}}).routes()
	daemon := daemonWriteRoutes(routes)
	client := daemonClientWriteRoutes(t, routes)
	stops := maps.Clone(fenceGuardStops)
	for name, reason := range keyedWriteGuardStops {
		if strings.HasPrefix(name, "store.Pool.") {
			stops[name] = reason
		}
	}
	guard := newWriteGuard(t, daemon, stops, fenceGuardAllowed, true)
	var offences []string
	for _, offence := range slices.Concat(guard.offences(), newFenceContexts(guard).offences()) {
		offences = append(offences, offence.at+" in "+offence.function+": "+offence.why)
	}
	slices.Sort(offences)
	offences = slices.Compact(offences)
	if len(offences) > 0 {
		t.Errorf("a route a Legion daemon's write reaches makes a write outside the transactions the fence's step runs in:\n\t%s\n"+
			"Make the write inside a transaction of the shared pool (s.begin, store.Pool.Begin) begun on the request's "+
			"context or one derived from it, whose commit runs the fence's step, or name its function in "+
			"fenceGuardAllowed with the reason it is no change of the daemon's write.",
			strings.Join(offences, "\n\t"))
	}
	for _, route := range slices.Sorted(maps.Keys(daemon)) {
		if guard.routes[route] == nil {
			t.Errorf("the guard finds no handler for %s, a route a daemon's write reaches", route)
		}
	}
	for _, route := range client {
		if !daemon[route.Name] {
			t.Errorf("the Legion daemon's client writes through %s, which the guard does not walk", route.Name)
		}
	}
	for _, function := range []string{
		"api.server.writeIssue", "api.server.storeArtifact", "api.server.createStoredMessage", "api.server.claimWrite",
		"api.server.recordGoingPosts", "api.server.insertSearchRecord", "api.server.sendCommentMention",
		"api.server.releaseMentionClaims",
	} {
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
