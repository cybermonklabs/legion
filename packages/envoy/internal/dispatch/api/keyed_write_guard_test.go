//go:build !race

// The guard is static, as the copy-lock guard it shares a graph with: the race detector adds
// nothing to it.

package api

import (
	"errors"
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

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// writeStatement is SQL that writes a row: an insert, an update (not a FOR UPDATE lock), a delete,
// a merge or a truncate, anywhere in the statement, a CTE's included.
var writeStatement = regexp.MustCompile(
	`\b(?:insert into|delete from|merge into|truncate)\b|\bupdate [a-z_."]+(?: (?:as )?[a-z_]+)? set\b`)

// sqlFunctionDefinition is the head of a create function in a migration: its name, after the
// schema that qualifies it where one does (public.), up to the parenthesis that opens its argument
// list. readSQLFunctions reads the list to the parenthesis that balances it, and the body after it.
// The name is the bare one, which a call matches (writingCallOf) with or without its schema.
var sqlFunctionDefinition = regexp.MustCompile(
	`(?i)create\s+(?:or\s+replace\s+)?function\s+(?:[a-z_][a-z0-9_]*\.)?([a-z_][a-z0-9_]*)\s*\(`)

// sqlFunctionBodyStart opens a create function's body in one of the two forms the migrations
// write: a dollar quote, its tag empty or a name ($$, $guard$), or the SQL standard's begin atomic.
var sqlFunctionBodyStart = regexp.MustCompile(`(?i)\$(?:[a-z_][a-z0-9_]*)?\$|\bbegin\s+atomic\b`)

// sqlAtomicToken is, in a begin atomic body, a comment, a string or a quoted name, each read whole
// so that no word in it counts, or a case or an end keyword: the end that closes no case closes
// the body.
var sqlAtomicToken = regexp.MustCompile(
	`(?is)--[^\n]*|/\*.*?\*/|\be'(?:[^'\\]|\\.|'')*'|'(?:[^']|'')*'|"(?:[^"]|"")*"|\b(case|end)\b`)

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
	// The mark of the head rows of the pull requests an issue write's links added or removed, made
	// after that write's transaction committed and marked the request's key (leaveRelinkedHeadsUnread),
	// as a try of its own (store.Pool.TryExec). The mark leaves rows unread for the reconcile's next
	// read, so a repeat after a takeover marks the same rows unread again; a failure is only logged.
	"delivery.Attributor.LeaveLinkedHeadsUnread": "marks the changed links' head rows unread after the issue's write marked its key, which a repeat marks again",
	// A landing's move of its bytes out of the rows that guarded them (docs.PgVersioned.moveLandedGuards),
	// which a mover of the docs Service runs once the transaction that stored the landing has
	// committed and its writer holds no lock (moveLandedLater). The landing's own row already holds
	// those bytes, so the move changes no document a read answers; each batch rewrites its rows and
	// drops their markers in one transaction, and a move that does not end is finished at the room's
	// next load (moveHeldGuardsLater), so a repeat of the request has nothing of it to make again.
	"docs.Service.runGuardMoves": "moves a stored landing's bytes out of their guarded rows after it committed, which the room's next load finishes where this process does not",
	// The wait of a write whose try was refused (store.TryWrite, WriteBatch.QueueTry), made once that
	// write's transaction has rolled back: it sends the refused statement again in tries it always
	// rolls back (probeHeldInsert), so it writes nothing that stays, and the write that follows runs in
	// a transaction of the shared pool with ctx's commit step.
	"store.Pool.WaitForRefusedTry": "probes a refused try's statement in transactions it always rolls back, which write nothing that stays",
	// A document's newest version at a cut, read in one batch of one or two selects on the bare pool
	// (versionAtTheCut), only where the context carries a cut: by the text read (documentText),
	// which the answers of PATCH /api/v2/artifacts/{id} and of the /api/v2 uploads share through
	// artifactRowsV2, by the block route and by the checks' read.
	// At a cut the store
	// sends the batch in a read-only transaction of its own (store.Pool.SendBatch), which refuses
	// every write.
	"api.server.versionAtTheCut": "reads at a cut, which no keyed write's context carries",
	// A held transaction of the shared pool (store.Pool.BeginHolding, which api's beginHolding and
	// store.Pool.BeginHoldingAndLock call). Before its BEGIN it waits for the hold's session-level
	// advisory locks on the connection it takes from the pool (holdRun.begin,
	// waitForSessionLockUntil), reads owner_lock's hash order for a step of several owners
	// (ownerHoldOrder) and, where it fails, gives every lock back (duty.FreeSessionLock of
	// pg_advisory_unlock_all): lock bookkeeping, which writes no row. It then begins on that
	// connection and hands back the transaction wrapped as store.Pool.begin wraps its own
	// (trackedTx), with the commit step ctx carries, which marks the request's key before COMMIT;
	// with nothing to hold or check it is store.Pool.begin. The check a step runs
	// (store.HoldStep.Then) is its caller's own function, which the walk follows from the call that
	// hands it to Then; and a raw pool or connection outside BeginHolding, api's beginHolding
	// included, is still refused.
	"store.Pool.BeginHolding": "opens a transaction of the shared pool that takes ctx's commit step, after lock waits that write no row",
	// A held run of the shared pool (store.Pool.RunHolding, which api's writeHoldingCommentOwners
	// calls). It waits for the steps' session-level advisory locks as BeginHolding does, and for each
	// step's rows in tries on the same connection (waitForHeldRows: a batch of set_config and the
	// step's wait statement, its own implicit transaction): lock bookkeeping, and for a comment list
	// with no watermark row the row itself, made at the value a missing row reads as
	// (commentWatermarkMade), which a repeat finds made and writes again as nothing. Each attempt
	// then begins on that connection, takes the keys and the rows without waiting, and runs the
	// attempt its caller passes - a function the walk follows from that call - in the transaction
	// wrapped as store.Pool.begin wraps its own (trackedTx), with the commit step ctx carries. A
	// TryWrite's busy statement is probed in a transaction the run rolls back (probeHeldInsert),
	// which writes nothing that stays.
	"store.Pool.RunHolding": "runs its caller's attempt in a transaction of the shared pool that takes ctx's commit step, after lock and row waits that write no row but a missing comment watermark at the value it reads as",
	// The owner row wait a held attempt's retry makes once that attempt's transaction has ended
	// (store.RetryHeld, through HoldRowsBusy.Wait and Pool.WaitForOwnerRows): one batch per try,
	// its own implicit transaction, of lock_timeout and statement_timeout set local, the hold's
	// application_name set local where it names one, and the row's lock - the owner's key selected
	// `for no key update` or `for share`, one of a level's row locks (ownerLockLevel.rowLocks),
	// which the try's end gives back. None of it writes a row. rowWaitProblems holds the function
	// to that: its one statement is that SendBatch, every statement it queues reads as no write or
	// is the row's statement, and package store sets that only from a level's row locks, each of
	// which reads as no write.
	"store.waitForOwnerRow": "waits for an owner row in a batch of set_config and a row lock, which writes no row",
	// A read of stored display trees (texttrees.Table.ReadKeys): each slice of at most a thousand
	// keys is one batch, its own implicit transaction, of its statement_timeout set local and one
	// select of text_trees, which writes no row.
	"texttrees.Table.readSlice": "reads stored display trees in a batch of set_config and a select, which writes no row",
	// The pool itself: its statement methods are what the guard looks for at their call sites.
	"store.Pool.Exec": "", "store.Pool.Query": "", "store.Pool.QueryRow": "", "store.Pool.SendBatch": "",
	"store.Pool.CopyFrom": "", "store.Pool.Begin": "", "store.Pool.BeginTx": "", "store.Pool.begin": "",
	// The pool running again a lone statement or batch a failover cut (store's rerunRows, rerunRow,
	// rerunBatch and rerunBatchRow, failover.go): what it sends again is the statement or batch its
	// caller handed Query, QueryRow or SendBatch, which the guard reads at that call, and a write it
	// sends again only where pgconn.SafeToRetry shows nothing of it was sent.
	"store.rerunRows.Next":      "runs again the caller's own Query, which the guard reads at its call",
	"store.rerunRow.Scan":       "runs again the caller's own QueryRow, which the guard reads at its call",
	"store.rerunBatch.Exec":     "sends again the caller's own batch, which the guard reads at its SendBatch",
	"store.rerunBatch.Query":    "sends again the caller's own batch, which the guard reads at its SendBatch",
	"store.rerunBatch.QueryRow": "sends again the caller's own batch, which the guard reads at its SendBatch",
	"store.rerunBatch.Close":    "sends again the caller's own batch, which the guard reads at its SendBatch",
	"store.rerunBatchRow.Scan":  "sends again the caller's own batch, which the guard reads at its SendBatch",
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
	// writingCall matches a call of any SQL function of which the migrations define an overload
	// that writes a row (writingFunctions): a statement that selects one writes as an insert does.
	writingCall *regexp.Regexp
}

// sqlFunction is one overload of a SQL function a migration creates: its name, and its argument
// list lower-cased with its whitespace collapsed and trimmed. Postgres tells a name's overloads
// apart by their argument types, so `create or replace function` with the list of an overload
// replaces that overload alone, and a list of other types adds another beside it. The same types
// spelt otherwise read here as another overload, which keeps the earlier body: that can add a name
// to writingFunctions, never drop one.
type sqlFunction struct{ name, arguments string }

// readSQLFunctions sets, in the order sql defines them, the body of each create function in sql
// (sqlFunctionDefinition) by its overload, lower-cased with its whitespace collapsed. A head in a
// comment (pgmigrate.WithoutComments) defines nothing. A definition runs at most to the next head,
// or to the end of sql, and its argument list and its body are read there alone, so a body is never taken
// from a later definition. A definition whose argument list does not close there, or whose body
// is in no form sqlFunctionBodyOf reads, is an error that names the function.
func readSQLFunctions(sql string, bodies map[sqlFunction]string) error {
	blanked := pgmigrate.WithoutComments(sql)
	heads := sqlFunctionDefinition.FindAllStringSubmatchIndex(blanked, -1)
	for n, head := range heads {
		definition := sql
		if n+1 < len(heads) {
			definition = sql[:heads[n+1][0]]
		}
		name, end := strings.ToLower(definition[head[2]:head[3]]), -1
		for i, depth := head[1], 1; i < len(definition) && end < 0; i++ {
			switch definition[i] {
			case '(':
				depth++
			case ')':
				if depth--; depth == 0 {
					end = i
				}
			}
		}
		if end < 0 {
			return fmt.Errorf("the argument list of %s has no closing parenthesis before the next definition", name)
		}
		body, err := sqlFunctionBodyOf(definition[end:])
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		arguments := strings.TrimSpace(sqlWhitespace.ReplaceAllString(strings.ToLower(definition[head[1]:end]), " "))
		bodies[sqlFunction{name, arguments}] = sqlWhitespace.ReplaceAllString(strings.ToLower(body), " ")
	}
	return nil
}

func TestReadSQLFunctionsKeepsHeadsOutsideComments(t *testing.T) {
	t.Parallel()
	for _, prefix := range []string{
		`select '/*';`,
		`select '--' as x; `,
		`/* /* */ create function hidden() returns void as $$ select 1 $$; */`,
	} {
		bodies := map[sqlFunction]string{}
		sql := prefix + "\ncreate function visible() returns void as $$ insert into t values ('--'); $$;"
		if err := readSQLFunctions(sql, bodies); err != nil {
			t.Fatal(err)
		}
		if len(bodies) != 1 || bodies[sqlFunction{"visible", ""}] != " insert into t values ('--'); " {
			t.Errorf("after %q the guard reads %v, want only visible with its original body", prefix, bodies)
		}
	}
}

// sqlFunctionBodyOf is the body of the create function whose text from the end of its argument
// list to the next definition, or to the end of its file, is rest: the text a dollar quote holds,
// to the next quote of the same tag, or a begin atomic body's statements, to the end that closes
// it (sqlAtomicToken). A statement that ends before either form opens, and a quote or an end
// that rest does not hold, are errors.
func sqlFunctionBodyOf(rest string) (string, error) {
	start := sqlFunctionBodyStart.FindStringIndex(rest)
	if start == nil || strings.Contains(rest[:start[0]], ";") {
		return "", errors.New("no body in a form the guard reads, a dollar quote or begin atomic, before the statement ends")
	}
	opening, statements := rest[start[0]:start[1]], rest[start[1]:]
	if strings.HasPrefix(opening, "$") {
		body, _, closed := strings.Cut(statements, opening)
		if !closed {
			return "", fmt.Errorf("no %s closes its body before the next definition", opening)
		}
		return body, nil
	}
	depth := 0
	for _, token := range sqlAtomicToken.FindAllStringSubmatchIndex(statements, -1) {
		switch {
		case token[2] < 0:
		case strings.EqualFold(statements[token[2]:token[3]], "case"):
			depth++
		case depth > 0:
			depth--
		default:
			return statements[:token[0]], nil
		}
	}
	return "", errors.New("no end closes its begin atomic body before the next definition")
}

// writingFunctions is every SQL function the module's migrations create of which an overload, as
// the latest migration to define that overload leaves it, writes a row - a write statement of its
// own, or a call of another such function - read from the migrations under root. A call names a
// function, never one of its overloads, so a name writes when any of its overloads does.
func writingFunctions(root string) ([]string, error) {
	paths, err := filepath.Glob(filepath.Join(root, "internal", "dispatch", "store", "migrations", "*.up.sql"))
	if err != nil {
		return nil, err
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("no migrations under %s", root)
	}
	slices.Sort(paths)
	bodies := map[sqlFunction]string{}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		if err := readSQLFunctions(string(data), bodies); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	}
	writing := map[string]bool{}
	for changed := true; changed; {
		changed = false
		calls := writingCallOf(slices.Collect(maps.Keys(writing)))
		for function, body := range bodies {
			if !writing[function.name] && (writeStatement.MatchString(body) || (calls != nil && calls.MatchString(body))) {
				writing[function.name], changed = true, true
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
// routes, the held begin and a check a handler hands a hold step, the held retry's owner row wait
// and the batch it stops at, the bare reads those handlers do make, the statement a caller names
// for a function that takes its SQL as a parameter, a statement sent through queryer on the pool
// and none sent on a transaction, the work a handler hands a Go method or starts with a go
// statement, and a select of a SQL function that writes, its schema named in its migration or not,
// but no select of a function that writes nothing, whatever form its body takes.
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
		// The walk goes into api's held begin, where it still refuses a raw pool or connection,
		// and stops at store.Pool.BeginHolding (keyedWriteGuardStops); a hold step's check
		// (store.HoldStep.Then) it follows from the call that hands it to Then: a live document
		// write's flush of the other rooms and its writer slot.
		"api.server.beginHolding", "docs.LiveWriteReservation.flushAndReserve",
		// The held retry's owner row wait outside its transaction (store.RetryHeld), whose one
		// batch the walk stops at, holding it to what the stop names (rowWaitProblems).
		"store.waitForOwnerRows",
	} {
		if !guard.reaches(function) {
			t.Errorf("the guard does not follow a keyed handler to %s", function)
		}
	}
	for _, problem := range guard.rowWaitProblems() {
		t.Error(problem)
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
		// A function whose migration names its schema: public.search_coverage_issue_refresh.
		"select search_coverage_issue_refresh($1)",
	} {
		if !guard.writes(statement) {
			t.Errorf("the guard does not read %q, a select of a SQL function that writes, as a write", statement)
		}
	}
	for _, statement := range []string{
		"select search_text($1), title_lexemes($2)",
		// A function whose body a tagged dollar quote holds ($guard$), followed in its migration by
		// a function whose body writes.
		"select attribution_database_refusal()",
	} {
		if guard.writes(statement) {
			t.Errorf("the guard reads %q, a select of SQL functions that write nothing, as a write", statement)
		}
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
// type's name (qualifiedType, sharedPool's form), or nil when call selects no method of a named
// type.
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
	receiver := qualifiedType(fn.Signature().Recv().Type())
	if receiver == "" {
		return nil, ""
	}
	return fn, receiver
}

// field is the struct field expr selects, named by its struct's package path and type name
// (qualifiedType) and the field's name (detachedField's form), or "" when expr selects no field of
// a named struct.
func (g *keyedWriteGuard) field(expr ast.Expr) string {
	selector, ok := ast.Unparen(expr).(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	selection, ok := g.graph.info.Selections[selector]
	if !ok || selection.Kind() != types.FieldVal {
		return ""
	}
	owner := qualifiedType(selection.Recv())
	if owner == "" {
		return ""
	}
	return owner + "." + selection.Obj().Name()
}

// qualifiedType is the package path and name of the named type t is or points at, and empty for
// any other type.
func qualifiedType(t types.Type) string {
	if pointer, isPointer := t.(*types.Pointer); isPointer {
		t = pointer.Elem()
	}
	named, ok := t.(*types.Named)
	if !ok || named.Obj().Pkg() == nil {
		return ""
	}
	return named.Obj().Pkg().Path() + "." + named.Obj().Name()
}

// The types the owner row wait's statements are read through (rowWaitProblems).
const (
	pgxBatch            = "github.com/jackc/pgx/v5.Batch"
	storeOwnerRowLock   = "github.com/sjawhar/envoy/internal/dispatch/store.ownerRowLock"
	storeOwnerLockLevel = "github.com/sjawhar/envoy/internal/dispatch/store.ownerLockLevel"
)

// rowWaitProblems holds the stop at store.waitForOwnerRow (keyedWriteGuardStops) to its reason:
// the function's one bare pool statement is a SendBatch, and every statement it queues on a batch
// is SQL the guard reads as no write, or the row's own statement (ownerRowLock.statement). Package
// store gives that field only a level's row lock (ownerLockLevel.rowLocks) or another row's
// statement, in a keyed literal and never by assignment, and gives a level its row locks only in
// its literal, each SQL the guard reads as no write. Each problem names where the reason breaks.
func (g *keyedWriteGuard) rowWaitProblems() []string {
	const stop = "store.waitForOwnerRow"
	wait := g.graph.named[stop]
	if wait == nil {
		return []string{"the guard finds no function " + stop + ", which keyedWriteGuardStops names"}
	}
	var problems []string
	noWrite := func(expression ast.Expr, pkg string) bool {
		text, known := literalText(expression, pkg, g.graph.constants)
		return known && !g.writes(sqlWhitespace.ReplaceAllString(strings.ToLower(text), " "))
	}
	sends, rows := 0, 0
	for _, call := range ownCalls(wait) {
		at := g.graph.line(wait.source, call)
		if receiver, method := g.poolMethod(call); receiver != "" {
			sends++
			if method != "SendBatch" {
				problems = append(problems, fmt.Sprintf("%s: %s makes a bare %s.%s, which the stop does not name", at, stop, receiver, method))
			}
			continue
		}
		if fn, receiver := g.method(call); fn == nil || receiver != pgxBatch || fn.Name() != "Queue" || len(call.Args) == 0 {
			continue
		}
		switch {
		case g.rowStatement(call.Args[0]):
			rows++
		case !noWrite(call.Args[0], wait.pkg):
			problems = append(problems, fmt.Sprintf("%s: %s queues a statement the guard cannot read as no write, and it is not the row's statement", at, stop))
		}
	}
	if sends != 1 || rows != 1 {
		problems = append(problems, fmt.Sprintf("%s makes %d bare pool statements and queues the row's statement %d times, want the one SendBatch of one row lock the stop names", stop, sends, rows))
	}
	rowLocks := 0
	for _, source := range g.graph.sources {
		pkg := source.file.Name.Name
		ast.Inspect(source.file, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.CompositeLit:
				kind := g.literalType(node)
				if kind != storeOwnerRowLock && kind != storeOwnerLockLevel {
					return true
				}
				for _, element := range node.Elts {
					pair, keyed := element.(*ast.KeyValueExpr)
					if !keyed {
						problems = append(problems, fmt.Sprintf("%s: a literal of %s sets its fields by position", g.graph.line(source, node), kind))
						break
					}
					switch key, _ := pair.Key.(*ast.Ident); {
					case key == nil:
					case kind == storeOwnerRowLock && key.Name == "statement":
						if index, ok := ast.Unparen(pair.Value).(*ast.IndexExpr); !g.rowStatement(pair.Value) && (!ok || !g.levelRowLocks(index.X)) {
							problems = append(problems, fmt.Sprintf("%s: a row's statement is set from neither a level's row lock nor another row's statement", g.graph.line(source, pair)))
						}
					case kind == storeOwnerLockLevel && key.Name == "rowLocks":
						locks, ok := ast.Unparen(pair.Value).(*ast.CompositeLit)
						if !ok {
							problems = append(problems, fmt.Sprintf("%s: a level's row locks are no literal the guard reads", g.graph.line(source, pair)))
							break
						}
						for _, lock := range locks.Elts {
							rowLocks++
							if entry, ok := lock.(*ast.KeyValueExpr); !ok || !noWrite(entry.Value, pkg) {
								problems = append(problems, fmt.Sprintf("%s: a level's row lock the guard cannot read as no write", g.graph.line(source, lock)))
							}
						}
					}
				}
			case *ast.AssignStmt:
				for _, target := range node.Lhs {
					target = ast.Unparen(target)
					if index, ok := target.(*ast.IndexExpr); ok {
						target = ast.Unparen(index.X)
					}
					if g.rowStatement(target) || g.levelRowLocks(target) {
						problems = append(problems, fmt.Sprintf("%s: a row's statement or a level's row locks are assigned outside their literal", g.graph.line(source, node)))
					}
				}
			}
			return true
		})
	}
	if rowLocks == 0 {
		problems = append(problems, "the guard reads no level's row locks (ownerLockLevel.rowLocks) in the module")
	}
	return problems
}

// literalType is the package path and name of the named type a composite literal spells, read off
// its type expression (the graph records no type of an expression, only what each name refers
// to); empty for a literal whose type is elided or not a named type.
func (g *keyedWriteGuard) literalType(literal *ast.CompositeLit) string {
	var name *ast.Ident
	switch spelled := ast.Unparen(literal.Type).(type) {
	case *ast.Ident:
		name = spelled
	case *ast.SelectorExpr:
		name = spelled.Sel
	default:
		return ""
	}
	object, ok := g.graph.info.Uses[name].(*types.TypeName)
	if !ok {
		return ""
	}
	return qualifiedType(object.Type())
}

// rowStatement reports whether expression is a row's statement (store's ownerRowLock.statement).
func (g *keyedWriteGuard) rowStatement(expression ast.Expr) bool {
	return g.field(expression) == storeOwnerRowLock+".statement"
}

// levelRowLocks reports whether expression is a level's row locks (store's
// ownerLockLevel.rowLocks).
func (g *keyedWriteGuard) levelRowLocks(expression ast.Expr) bool {
	return g.field(expression) == storeOwnerLockLevel+".rowLocks"
}
