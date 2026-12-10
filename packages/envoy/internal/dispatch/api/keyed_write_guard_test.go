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

// poolStatementReceivers are the types whose statement methods run SQL outside any transaction of
// the shared pool, so outside the commit step: the shared pool's own bare statements, and every
// pool or connection handed out beside it, whose transactions the step never joins either.
// store.Queryer is listed for the handle store.AsOwnerIn hands the rule it runs: on a pool, each
// statement sent through it runs as the owner in a transaction of its own (store.ownerStatements),
// which the commit step never joins. store.Queryer is also the module's shared read interface,
// which a reader is handed a transaction as, so a statement sent through one is judged as the
// pool's own bare ones are only where the guard traces it to that handle on a pool
// (ownerHandleOnPool). Any other is counted (queryerStatements) and left, as a statement through
// any interface is: a pool handed to a store.Queryer parameter outside store.AsOwnerIn is not
// judged.
var poolStatementReceivers = map[string]bool{
	sharedPool:                             true,
	"github.com/jackc/pgx/v5/pgxpool.Pool": true,
	"github.com/jackc/pgx/v5/pgxpool.Conn": true,
	"github.com/jackc/pgx/v5.Conn":         true,
	sharedReadInterface:                    true,
}

// sharedReadInterface is store.Queryer, whose statements the guard judges only where it traces
// them to store.AsOwnerIn's handle on a pool (ownerHandleOnPool).
const sharedReadInterface = "github.com/sjawhar/envoy/internal/dispatch/store.Queryer"

// poolTransaction is pgx.Tx, what the shared pool's Begin answers: store.AsOwnerIn handed one runs
// its rule on that transaction itself.
const poolTransaction = "github.com/jackc/pgx/v5.Tx"

// ownerRuleRunner is store.AsOwnerIn, whose rule's first parameter is the handle it runs the rule
// on: the store.Queryer it is handed, a transaction itself, or a pool's handle.
const ownerRuleRunner = "github.com/sjawhar/envoy/internal/dispatch/store.AsOwnerIn"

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
	// The post-commit mark an issue write leaves on the open or merged head rows of the pull
	// requests whose links it changed (delivery.Attributor.LeaveLinkedHeadsUnread): it runs as the
	// owner after that issue write's own transaction committed and marked the key; setting
	// checked_at = null again changes nothing; a failure is only logged, and the write is never
	// undone for it.
	"api.server.leaveRelinkedHeadsUnread": "marks linked pull request heads unread after the issue write marked its key; idempotent and only logged on failure",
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
	// store.AsOwnerIn's handle on a pool: as the pool's, its statement methods are judged where a
	// rule calls them (store.Queryer, above), by the SQL it names there.
	"store.ownerStatements.Query": "", "store.ownerStatements.QueryRow": "",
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
	// The listener's answer, stored for every process (route_roster), which a write that judges a
	// session's sight refreshes before its transaction opens (refreshSightRecord, which runs
	// refreshListenerRecord on a context taken from the server's lifetime, never the request's).
	// It is the server's own listener record, never the request's write: a stored answer replaces
	// one only when it was sent later (storeRouteRosterQuery), so a repeat after a crash stores the
	// newer answer or nothing, and no Idempotency-Key is involved.
	"api.server.storeRouteRoster": "stores the server's own listener record on the server's lifetime context, newest sent_at winning, which no key marks",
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
	// queryerStatements is every statement a keyed handler reaches through a store.Queryer that the
	// guard does not trace to store.AsOwnerIn's handle on a pool, by the function that makes it:
	// what it leaves, the statements of the request's own transaction among them.
	queryerStatements map[string]int
	// carriers is every reached function that runs a statement whose SQL is one of its own
	// parameters, by that parameter's index: its callers name the SQL, and are read instead.
	carriers map[*types.Func]int
	// parameters is every parameter of a declared function, by its variable: what a store.Queryer
	// parameter is traced back through to the arguments its callers hand it.
	parameters map[*types.Var]guardParameter
	// sites is every call a reached function makes, by the declared function it runs
	// (traceOwnerHandles).
	sites map[*types.Func][]guardCall
	// ownerRules is the handle parameter of each rule a reached function hands store.AsOwnerIn, with
	// the store.Queryer that call hands AsOwnerIn to run the rule on (traceOwnerHandles).
	ownerRules map[*types.Var]ast.Expr
	// writingCall matches a call of any SQL function the migrations define to write a row
	// (writingFunctions): a statement that selects one writes as an insert does.
	writingCall *regexp.Regexp
}

// guardParameter is one parameter of a declared function: the function, and the parameter's
// index.
type guardParameter struct {
	function *types.Func
	index    int
}

// guardCall is one call a reached function makes, and shift, how many of its arguments come
// before the first parameter of the function it runs: one for a method expression
// ((*T).M(x, …)), whose first argument is the receiver, none otherwise.
type guardCall struct {
	call  *ast.CallExpr
	shift int
}

// argument is what the call hands the parameter index of the function it runs, nil where it hands
// none.
func (site guardCall) argument(index int) ast.Expr {
	if index += site.shift; index < len(site.call.Args) {
		return site.call.Args[index]
	}
	return nil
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
// (backgroundWork.goDetached) runs after the handler's commit step has stopped and is no write of
// the request's. In every function it reaches, a write statement - its SQL read as the other static
// guards read it, through the caller that names it when the function takes it as a parameter, and
// a statement that calls a SQL function a migration defines to write counted as one - run on the
// shared pool itself or on any other pool or connection is refused, and so is a transaction begun
// on one of those others, which the commit step never joins, unless it is read-only. A statement
// whose SQL it cannot read at all is refused too, since it cannot be told from a write.
// keyedWriteGuardStops and keyedWriteGuardAllowed name, with their reasons, what it leaves.
//
// A statement sent through a store.Queryer, the module's shared read interface, is one of those
// bare pool statements only where it is store.AsOwnerIn's handle on a pool (ownerHandleOnPool):
// the handle a rule handed AsOwnerIn is given, or a parameter a reached call hands that handle on
// to, where AsOwnerIn was handed a pool, or a store.Queryer whose source the guard cannot follow.
// A store.Queryer that is the route's own transaction is no bare statement. The subtests hold the
// guard to both over a planted module (plantedKeyedWriteSources): a write on AsOwnerIn's handle on
// a pool, on that handle handed on through a parameter and on the handle of a source the guard
// cannot follow is refused; a write through a store.Queryer that is the route's transaction, made
// as the keyed result route makes its row (specresults.Insert, spec_results.go), and a write on
// the handle of AsOwnerIn handed that transaction, are left.
func TestEveryKeyedWriteCommitsInsideATransactionTheMarkHooks(t *testing.T) {
	t.Parallel()
	planted := plantedKeyedWriteGraph(t)
	for _, control := range []struct {
		name, handler string
		// statement is the function that makes the planted write: a declared function, or a
		// function literal declared in it.
		statement string
		refused   bool
	}{
		{"a write on the owner handle of a pool is refused", "api.server.writeOnTheOwnerHandle", "api.server.writeOnTheOwnerHandle", true},
		{"a write on the owner handle handed on through a parameter is refused", "api.server.writeThroughAHelper", "api.insertPlanted", true},
		{"a write on the owner handle of a source the guard cannot follow is refused", "api.server.writeOnAnUnfollowedSource", "api.server.writeOnAnUnfollowedSource", true},
		{"a write through a store.Queryer that is the route's transaction is left", "api.server.recordResult", "specresults.Insert", false},
		{"a write on the owner handle of the route's transaction is left", "api.server.writeOnTheOwnerHandleInATransaction", "api.server.writeOnTheOwnerHandleInATransaction", false},
	} {
		t.Run(control.name, func(t *testing.T) {
			handler := planted.named[control.handler]
			if handler == nil {
				t.Fatalf("the planted module declares no %s", control.handler)
			}
			guard := keyedWriteGuardOver(planted, nil)
			guard.walk(handler)
			offences := guard.offences()
			refused := slices.ContainsFunc(offences, func(offence keyedWriteOffence) bool {
				return namesFunction(offence.function, control.statement) && strings.HasPrefix(offence.why, "a bare write: insert into planted")
			})
			left := 0
			for function, count := range guard.queryerStatements {
				if namesFunction(function, control.statement) {
					left += count
				}
			}
			switch {
			case control.refused && !refused:
				t.Errorf("the guard does not refuse the planted write in %s: offences %v", control.statement, offences)
			case !control.refused && (len(offences) > 0 || left == 0):
				t.Errorf("the guard does not leave the planted write in %s as the route's transaction's: offences %v, statements left %v",
					control.statement, offences, guard.queryerStatements)
			}
		})
	}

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

// namesFunction reports whether name, a function the guard reads, is function or a function
// literal declared in it.
func namesFunction(name, function string) bool {
	return name == function || (strings.HasPrefix(name, "the function literal at ") && strings.HasSuffix(name, " in "+function))
}

// plantedKeyedWriteSources is the module the subtests of
// TestEveryKeyedWriteCommitsInsideATransactionTheMarkHooks run the guard over: stand-ins for pgx's
// Tx and for the store's Pool, Queryer and AsOwnerIn at their real import paths, so the guard
// names their types as it names the server's; a writer of one row through a store.Queryer, as
// specresults.Insert is; and a server whose handlers each make one planted write through a
// store.Queryer, each handler's name saying through which.
var plantedKeyedWriteSources = map[string]string{
	"github.com/jackc/pgx/v5": `package pgx

type Row interface{ Scan(dest ...any) error }

type Rows interface{ Close() }

type Tx interface {
	Query(ctx any, sql string, args ...any) (Rows, error)
	QueryRow(ctx any, sql string, args ...any) Row
	Commit(ctx any) error
}
`,
	"github.com/sjawhar/envoy/internal/dispatch/store": `package store

import "github.com/jackc/pgx/v5"

type Queryer interface {
	Query(ctx any, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx any, sql string, args ...any) pgx.Row
}

type Pool struct{ tx pgx.Tx }

func (p *Pool) Begin(ctx any) (pgx.Tx, error) { return p.tx, nil }

func (p *Pool) Query(ctx any, sql string, args ...any) (pgx.Rows, error) {
	return p.tx.Query(ctx, sql, args...)
}

func (p *Pool) QueryRow(ctx any, sql string, args ...any) pgx.Row {
	return p.tx.QueryRow(ctx, sql, args...)
}

func AsOwnerIn(ctx any, q Queryer, fn func(q Queryer) error) error { return fn(q) }
`,
	"planted/specresults": `package specresults

import "github.com/sjawhar/envoy/internal/dispatch/store"

func Insert(ctx any, q store.Queryer, verdict string) error {
	return q.QueryRow(ctx, "insert into planted (verdict) values ($1) returning id", verdict).Scan()
}
`,
	"planted/api": `package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"planted/specresults"
)

type server struct {
	pool   *store.Pool
	reader store.Queryer
}

func (s *server) writeOnTheOwnerHandle(ctx any) {
	_ = store.AsOwnerIn(ctx, s.pool, func(q store.Queryer) error {
		return q.QueryRow(ctx, "insert into planted (id) values (1)").Scan()
	})
}

func (s *server) writeThroughAHelper(ctx any) {
	_ = store.AsOwnerIn(ctx, s.pool, func(q store.Queryer) error { return insertPlanted(ctx, q) })
}

func insertPlanted(ctx any, q store.Queryer) error {
	return q.QueryRow(ctx, "insert into planted (id) values (2)").Scan()
}

func (s *server) writeOnAnUnfollowedSource(ctx any) {
	_ = store.AsOwnerIn(ctx, s.reader, func(q store.Queryer) error {
		return q.QueryRow(ctx, "insert into planted (id) values (3)").Scan()
	})
}

func (s *server) recordResult(ctx any) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return
	}
	if err := specresults.Insert(ctx, tx, "pass"); err != nil {
		return
	}
	_ = tx.Commit(ctx)
}

func (s *server) writeOnTheOwnerHandleInATransaction(ctx any) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return
	}
	_ = store.AsOwnerIn(ctx, tx, func(q store.Queryer) error {
		return q.QueryRow(ctx, "insert into planted (id) values (4)").Scan()
	})
	_ = tx.Commit(ctx)
}
`,
}

// plantedKeyedWriteGraph type-checks plantedKeyedWriteSources, written into a directory of the
// test's own, through the copy-lock guard's importer, and builds the graph over it as
// buildCopyLockGraph builds the server's (newLockGraph), as plantedSpecWriterGraph builds its own.
func plantedKeyedWriteGraph(t *testing.T) *lockGraph {
	t.Helper()
	root := t.TempDir()
	listed := map[string]listedPackage{}
	for path, source := range plantedKeyedWriteSources {
		dir := filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "planted.go"), []byte(source), 0o644); err != nil {
			t.Fatal(err)
		}
		listed[path] = listedPackage{ImportPath: path, Dir: dir, GoFiles: []string{"planted.go"}, Module: &struct{ Main bool }{Main: true}}
	}
	modules := &moduleImporter{
		fset:     token.NewFileSet(),
		listed:   listed,
		exported: plantedImports{},
		checked:  map[string]*types.Package{},
		info: &types.Info{
			Defs:       map[*ast.Ident]types.Object{},
			Uses:       map[*ast.Ident]types.Object{},
			Selections: map[*ast.SelectorExpr]*types.Selection{},
		},
	}
	if _, err := modules.Import("planted/api"); err != nil {
		t.Fatalf("type-check the planted module: %v", err)
	}
	if len(modules.problems) > 0 {
		t.Fatalf("type-check the planted module: %v", modules.problems)
	}
	constants, err := stringConstants(modules.sources)
	if err != nil {
		t.Fatal(err)
	}
	return newLockGraph(root, modules, constants)
}

// TestTheKeyedWriteGuardSeesWhatItGuards holds the guard to what it must see, so it cannot pass by
// seeing nothing: every keyed write route of the table, the writes behind the comment and send
// routes, the bare reads those handlers do make, the statement a caller names for a function that
// takes its SQL as a parameter, the work a handler hands a Go method or starts with a go statement,
// a select of a SQL function that writes, and the keyed result route's write through a
// store.Queryer in the transaction it begins, which it leaves.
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
	// The keyed result route hands specresults.Insert the transaction it begins (s.begin,
	// spec_results.go): the guard reaches that write and leaves it as the transaction's.
	if !guard.reaches("specresults.Insert") || guard.queryerStatements["specresults.Insert"] == 0 {
		t.Errorf("the guard does not reach specresults.Insert's write through the keyed result route's transaction "+
			"(reached %t, statements left there %d)", guard.reaches("specresults.Insert"), guard.queryerStatements["specresults.Insert"])
	}
	if guard.graph.named["docs.Service.documentRooms"] != nil && guard.reaches("docs.Service.documentRooms") {
		object := guard.objects[guard.graph.named["docs.Service.documentRooms"]]
		if _, carries := guard.carriers[object]; !carries {
			t.Error("the guard does not read docs.Service.documentRooms's SQL through its callers")
		}
	}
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
	writing, err := writingFunctions(graph.root)
	if err != nil {
		t.Fatalf("read the SQL functions the migrations define: %v", err)
	}
	guard := keyedWriteGuardOver(graph, writingCallOf(writing))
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

// keyedWriteGuardOver is a guard over graph that has walked no handler yet, writingCall matching a
// call of a SQL function that writes (writingCallOf), nil where there is none.
func keyedWriteGuardOver(graph *lockGraph, writingCall *regexp.Regexp) *keyedWriteGuard {
	guard := &keyedWriteGuard{
		graph: graph, objects: map[*lockFunction]*types.Func{}, routes: map[string]*lockFunction{},
		reached: map[*lockFunction]bool{}, poolStatements: map[string]int{}, queryerStatements: map[string]int{},
		carriers: map[*types.Func]int{}, parameters: map[*types.Var]guardParameter{}, writingCall: writingCall,
	}
	for object, fn := range graph.declared {
		guard.objects[fn] = object
		parameters := object.Signature().Params()
		for index := range parameters.Len() {
			guard.parameters[parameters.At(index)] = guardParameter{object, index}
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
// work inside its request, where a write commits while the mark is live. Only goDetached is
// presumed to run after the handler (detached), so a bare write anywhere else - a timer's callback
// included - is named, and moves into a transaction or onto goDetached.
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

// detached reports whether call hands its work to the server's background tracker
// (backgroundWork.goDetached), which runs it on a goroutine of its own after the handler's commit
// step has ended: the one way a keyed handler starts work that is not the request's.
func (g *keyedWriteGuard) detached(call *ast.CallExpr) bool {
	selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return false
	}
	selection, ok := g.graph.info.Selections[selector]
	return ok && selection.Obj().Name() == "goDetached"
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
// carrier names. A statement through a store.Queryer is one of them only where it is
// store.AsOwnerIn's handle on a pool (ownerHandleOnPool); any other is counted in
// queryerStatements and left.
func (g *keyedWriteGuard) offences() []keyedWriteOffence {
	g.traceOwnerHandles()
	var offences []keyedWriteOffence
	refuse := func(fn *lockFunction, call ast.Node, why string) {
		if _, allowed := keyedWriteGuardAllowed[fn.name]; !allowed {
			offences = append(offences, keyedWriteOffence{g.graph.line(fn.source, call), fn.name, why})
		}
	}
	judge := func(fn *lockFunction, call ast.Node, sql ast.Expr, what string) {
		text, known := literalText(sql, fn.pkg, g.graph.constants)
		statement := sqlWhitespace.ReplaceAllString(strings.ToLower(text), " ")
		switch {
		case !known:
			refuse(fn, call, "a bare "+what+" whose SQL the guard cannot read, so cannot tell from a write: name it with a constant")
		case g.writes(statement):
			refuse(fn, call, "a bare write: "+statement)
		}
	}
	for fn := range g.reached {
		for _, call := range ownCalls(fn) {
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
				if receiver == sharedReadInterface && !g.ownerHandleOnPool(call) {
					g.queryerStatements[fn.name]++
					continue
				}
				g.poolStatements[fn.name]++
				if carrier, index, carried := g.parameter(fn, call.Args[1]); carried {
					g.carriers[carrier] = index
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

// traceOwnerHandles reads off every reached function the calls ownerHandleOnPool follows: each
// call of a declared function (sites), and each rule handed store.AsOwnerIn with the store.Queryer
// that call hands it (ownerRules).
func (g *keyedWriteGuard) traceOwnerHandles() {
	g.sites, g.ownerRules = map[*types.Func][]guardCall{}, map[*types.Var]ast.Expr{}
	for fn := range g.reached {
		for _, call := range ownCalls(fn) {
			named, shift := g.namedCallee(call)
			if named == nil {
				continue
			}
			for _, target := range g.graph.funcTargets(named) {
				if object := g.objects[target]; object != nil {
					g.sites[object] = append(g.sites[object], guardCall{call: call, shift: shift})
				}
			}
			if named.Pkg() != nil && named.Pkg().Path()+"."+named.Name() == ownerRuleRunner && len(call.Args) == 3 {
				for _, handle := range g.ruleHandles(call.Args[2]) {
					g.ownerRules[handle] = call.Args[1]
				}
			}
		}
	}
}

// namedCallee is the declared function or method call runs by name, nil for a call of a function
// value, and how many of its arguments come before that function's first parameter (guardCall).
func (g *keyedWriteGuard) namedCallee(call *ast.CallExpr) (*types.Func, int) {
	fun := ast.Unparen(call.Fun)
	switch generic := fun.(type) {
	case *ast.IndexExpr:
		fun = generic.X
	case *ast.IndexListExpr:
		fun = generic.X
	}
	switch f := fun.(type) {
	case *ast.Ident:
		named, _ := g.graph.info.Uses[f].(*types.Func)
		return named, 0
	case *ast.SelectorExpr:
		selection, ok := g.graph.info.Selections[f]
		if !ok {
			named, _ := g.graph.info.Uses[f.Sel].(*types.Func)
			return named, 0
		}
		named, _ := selection.Obj().(*types.Func)
		if selection.Kind() == types.MethodExpr {
			return named, 1
		}
		return named, 0
	}
	return nil, 0
}

// ruleHandles is the handle parameter of rule, a function store.AsOwnerIn is handed to run: the
// first parameter of a function literal, or of each declared function rule names.
func (g *keyedWriteGuard) ruleHandles(rule ast.Expr) []*types.Var {
	if literal, ok := ast.Unparen(rule).(*ast.FuncLit); ok {
		if parameters := literal.Type.Params; parameters != nil && len(parameters.List) > 0 && len(parameters.List[0].Names) > 0 {
			if handle, ok := g.graph.info.Defs[parameters.List[0].Names[0]].(*types.Var); ok {
				return []*types.Var{handle}
			}
		}
		return nil
	}
	var handles []*types.Var
	for _, fn := range g.graph.functionValue(rule) {
		if object := g.objects[fn]; object != nil && object.Signature().Params().Len() > 0 {
			handles = append(handles, object.Signature().Params().At(0))
		}
	}
	return handles
}

// ownerHandleOnPool reports whether the store.Queryer call sends its statement through may be
// store.AsOwnerIn's handle on a pool: the handle a rule handed AsOwnerIn is given, where the
// store.Queryer that AsOwnerIn was handed may be a pool (mayBePool), or a parameter of a declared
// function that a reached call hands such a handle, through as many parameters as it is handed on
// through. A store.Queryer the guard reads anywhere else (a field, a variable, a call's answer) is
// not followed, as a pool handed to a store.Queryer parameter outside AsOwnerIn is not.
func (g *keyedWriteGuard) ownerHandleOnPool(call *ast.CallExpr) bool {
	selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	return ok && g.handedOwnerHandle(selector.X, map[*types.Var]bool{})
}

// handedOwnerHandle is ownerHandleOnPool for value, a store.Queryer, seen holding the variables
// already followed.
func (g *keyedWriteGuard) handedOwnerHandle(value ast.Expr, seen map[*types.Var]bool) bool {
	variable := g.variableOf(value)
	if variable == nil || seen[variable] {
		return false
	}
	seen[variable] = true
	if source, handle := g.ownerRules[variable]; handle {
		return g.mayBePool(source, map[*types.Var]bool{})
	}
	parameter, declared := g.parameters[variable]
	if !declared {
		return false
	}
	for _, site := range g.sites[parameter.function] {
		if argument := site.argument(parameter.index); argument != nil && g.handedOwnerHandle(argument, seen) {
			return true
		}
	}
	return false
}

// mayBePool reports whether source, the store.Queryer a reached call hands store.AsOwnerIn, may be a
// pool: a value of a pool's or a connection's type (poolStatementReceivers) is one and a
// transaction (pgx.Tx) is none; a parameter of a declared function is one where a reached call
// hands it one, or where the guard finds no reached call of it; a rule's handle is one where its
// own AsOwnerIn's source is; and a source of any other form, which the guard cannot follow, is
// taken for one. seen holds the variables already followed.
func (g *keyedWriteGuard) mayBePool(source ast.Expr, seen map[*types.Var]bool) bool {
	switch name := namedTypeOf(g.typeOf(source)); {
	case name == poolTransaction:
		return false
	case name != sharedReadInterface && poolStatementReceivers[name]:
		return true
	}
	variable := g.variableOf(source)
	if variable == nil {
		return true
	}
	if seen[variable] {
		return false
	}
	seen[variable] = true
	if outer, handle := g.ownerRules[variable]; handle {
		return g.mayBePool(outer, seen)
	}
	parameter, declared := g.parameters[variable]
	if !declared || len(g.sites[parameter.function]) == 0 {
		return true
	}
	for _, site := range g.sites[parameter.function] {
		if argument := site.argument(parameter.index); argument == nil || g.mayBePool(argument, seen) {
			return true
		}
	}
	return false
}

// typeOf is the type of value where the guard reads it without the type checker's types of
// expressions: a variable's, a field's, or the one result of a call of a declared function. It is
// nil for any other expression.
func (g *keyedWriteGuard) typeOf(value ast.Expr) types.Type {
	switch v := ast.Unparen(value).(type) {
	case *ast.Ident:
		if variable, ok := g.graph.info.Uses[v].(*types.Var); ok {
			return variable.Type()
		}
	case *ast.SelectorExpr:
		if selection, ok := g.graph.info.Selections[v]; ok {
			if selection.Kind() == types.FieldVal {
				return selection.Type()
			}
			return nil
		}
		if variable, ok := g.graph.info.Uses[v.Sel].(*types.Var); ok {
			return variable.Type()
		}
	case *ast.CallExpr:
		if named, _ := g.namedCallee(v); named != nil && named.Signature().Results().Len() == 1 {
			return named.Signature().Results().At(0).Type()
		}
	}
	return nil
}

// variableOf is the variable value names, nil for any other expression.
func (g *keyedWriteGuard) variableOf(value ast.Expr) *types.Var {
	ident, ok := ast.Unparen(value).(*ast.Ident)
	if !ok {
		return nil
	}
	variable, _ := g.graph.info.Uses[ident].(*types.Var)
	return variable
}

// namedTypeOf is the package path and name of t, or of the element of t where t is a pointer, ""
// for a type that names none.
func namedTypeOf(t types.Type) string {
	if t == nil {
		return ""
	}
	if pointer, ok := types.Unalias(t).(*types.Pointer); ok {
		t = pointer.Elem()
	}
	named, ok := types.Unalias(t).(*types.Named)
	if !ok || named.Obj().Pkg() == nil {
		return ""
	}
	return named.Obj().Pkg().Path() + "." + named.Obj().Name()
}

// parameter reports whether sql is a parameter of a declared function, which one and which of its
// parameters: one of fn's own, or, where fn is a function literal, one of the function that
// declares the parameter the literal captures (store.AsOwnerIn's rule is such a literal, sending the
// statement its declaring function was given). The SQL is then judged where that function's
// callers name it.
func (g *keyedWriteGuard) parameter(fn *lockFunction, sql ast.Expr) (*types.Func, int, bool) {
	ident, ok := ast.Unparen(sql).(*ast.Ident)
	if !ok {
		return nil, 0, false
	}
	used := g.graph.info.Uses[ident]
	if object := g.objects[fn]; object != nil {
		if index, found := parameterIndex(object, used); found {
			return object, index, true
		}
		return nil, 0, false
	}
	for object := range g.graph.declared {
		if index, found := parameterIndex(object, used); found {
			return object, index, true
		}
	}
	return nil, 0, false
}

// parameterIndex is which of object's parameters used is.
func parameterIndex(object *types.Func, used types.Object) (int, bool) {
	parameters := object.Signature().Params()
	for index := range parameters.Len() {
		if used == parameters.At(index) {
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
	selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return "", ""
	}
	selection, ok := g.graph.info.Selections[selector]
	if !ok {
		return "", ""
	}
	fn, ok := selection.Obj().(*types.Func)
	if !ok || fn.Signature().Recv() == nil {
		return "", ""
	}
	recv := fn.Signature().Recv().Type()
	if pointer, isPointer := recv.(*types.Pointer); isPointer {
		recv = pointer.Elem()
	}
	named, ok := recv.(*types.Named)
	if !ok || named.Obj().Pkg() == nil {
		return "", ""
	}
	name := named.Obj().Pkg().Path() + "." + named.Obj().Name()
	if !poolStatementReceivers[name] {
		return "", ""
	}
	return name, fn.Name()
}
