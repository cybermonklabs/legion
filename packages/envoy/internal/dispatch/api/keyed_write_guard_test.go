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

	"github.com/sjawhar/envoy/internal/dispatch/sourcetest"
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
// store.Queryer is listed too. It is the handle store.AsOwnerIn hands the rule it runs, and on a
// pool each statement sent through that handle runs as the owner in a transaction of its own
// (store.ownerStatements), which the commit step never joins. It is also the module's shared read
// interface, which a reader is handed a pool, a connection or a transaction as. So the guard
// traces what each store.Queryer a keyed handler reaches is handed (queryerSources):
//   - a statement through one is left where every source the trace finds is a transaction
//     (pgx.Tx, what s.begin and the pool's Begin answer), and judged as the pool's own bare
//     ones are anywhere else: a write the guard reads is refused;
//   - a statement whose SQL the guard cannot read is refused only where the trace finds a pool or
//     a connection among its sources, the source of store.AsOwnerIn's handle counting as one
//     where the trace cannot follow it, and the function making it is not on keyedWriteGuardReads.
var poolStatementReceivers = map[string]bool{
	sharedPool:                             true,
	"github.com/jackc/pgx/v5/pgxpool.Pool": true,
	"github.com/jackc/pgx/v5/pgxpool.Conn": true,
	"github.com/jackc/pgx/v5.Conn":         true,
	sharedReadInterface:                    true,
}

// sharedReadInterface is store.Queryer, whose statements the guard judges by what the trace finds
// it is handed (queryerSources).
const sharedReadInterface = "github.com/sjawhar/envoy/internal/dispatch/store.Queryer"

// poolTransaction is pgx.Tx, what s.begin and the shared pool's Begin answer: a statement through
// one runs inside that transaction, and store.AsOwnerIn handed one runs its rule on it.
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

// keyedWriteRead is one entry of keyedWriteGuardReads: where the function sends its statement, as
// the entry was reviewed, and why every text the function builds for it only reads.
type keyedWriteRead struct {
	at, why string
}

// keyedWriteGuardReads are the functions whose statement through a store.Queryer the guard cannot
// read the SQL of, and traces a pool or a connection into from a keyed handler (queryerSources):
// each one's statement is left, as a read the entry's reason shows. A reviewer checks each reason
// against the code that builds the text. The list holds what the trace flags and nothing else:
// TestEveryKeyedWriteCommitsInsideATransactionTheMarkHooks refuses a flagged statement of a
// function the list does not name, and an entry whose function the trace flags no statement of.
var keyedWriteGuardReads = map[string]keyedWriteRead{
	// Reached with the pool from the docs sockets' admission and recheck (s.store.Pool,
	// docs/socket_admission.go, docs/socket_recheck.go) and from deliverymask.Readers, whose q
	// holds the pool the event frames and the outbox build it on (api/delivery_frames.go,
	// outbox/delivery_subjects.go).
	"access.Resolve": {"internal/dispatch/access/access.go:548",
		"VisibleProjectsSQL() takes no argument and answers one text: a select from a `with deployment, person, viewer` " +
			"list over projects and people, aggregating the keys of the projects the viewer sees, whose only other reads " +
			"are store.PersonSeesProjectSQLIn's exists selects of project_access and access_group_members; no CTE of it " +
			"modifies a row, and it calls built-in functions alone"},
	// Reached with the system pool from readSight (s.sightPool, api/session_sight.go), which every
	// write that judges a session's sight runs before its transaction opens.
	"access.ReadSessionSight": {"internal/dispatch/access/session_sight.go:179",
		"SessionSightSQL is one text, built once when the package loads: a select of projects cross joined with " +
			"unnest($1), filtered by key, whose columns SessionSeesProjectClause and SightListSQL build of exists and " +
			"scalar selects of session_owners, people, project_access, access_group_members, session_token_projects, " +
			"route_roster and route_roster_session_projects"},
	// Reached with the pool from keptDecision (s.deps.Store.Pool, api/decisions.go), which the keep
	// route answers its decision by.
	"decisionread.readNodes": {"internal/dispatch/decisionread/decisions.go:335",
		"nodesRead() takes no argument and answers one text: a select of unnest($1, $2) joined to graph_nodes under " +
			"refs.VisibleRow's predicate, with lateral selects of asks, artifacts and document_blocks and scalar selects " +
			"of document_block_texts, artifact_versions, document_indexed_versions, document_block_versions and " +
			"decision_keeps; every other piece is a kind constant"},
	// Reached with the pool from readResultRequest (s.readyPool, api/results.go) through
	// refuseUnknownCommit and linkedRepositories (api/results_linked.go), before a result's
	// transaction opens.
	"delivery.Attributor.LinkedPullRequests": {"internal/dispatch/delivery/linked_pull_requests.go:124",
		"a.linkedQuery is linkedPullRequestsQuery(renames), which NewAttributor builds once: a `with recursive` select " +
			"from linked_pulls, whose terms (linkedPullRequestTerms) select from issue_external_links, issues and the " +
			"issue's repositories (refs.IssueRepoTerms); the rename pairs enter only as the expressions " +
			"refs.CanonicalRepoSQL and attributionHeld write of them"},
	// Reached with the pool from readResultRequest through refuseUnknownCommit, as
	// LinkedPullRequests is, and from the results read's comparisons (api/results_ci.go,
	// api/results_head_bases.go).
	"delivery.Attributor.HeadsAttributedTo": {"internal/dispatch/delivery/pull_request_heads.go:1415",
		"headsStatement.query answers one of the two texts NewAttributor builds once (headsAttributedRead): the " +
			"writer's, a `with recursive` select over linkedPullRequestTerms and public.pull_request_heads " +
			"(storedHeadsRelation), and the answered one, whose WITH lays the caller's own GitHub answers, bound as " +
			"arrays, over those rows (answeredHeadsRelation); both end in headsAttributedQuery's select, and neither " +
			"holds an insert, an update, a delete or a merge"},
	// Reached from ReplaceText with s.queryFrom(ctx) (docs/mutation.go), which answers the pool where
	// the context carries no ledger's transaction.
	"docs.Service.openAnchoredMarks": {"internal/dispatch/docs/anchor_refresh.go:67",
		"target.statement is one of the two texts openAnchoredMarksQuery builds once, when the package loads: " +
			"OpenAnchoredAsksStatement and OpenAnchoredCommentsStatement, each one select of id, anchor and a mark type " +
			"from asks or comments under anchoredOn's anchor test, whose id test reads the ids that target's stable owner " +
			"lookup answers (dispatch_document_anchor_target_asks, dispatch_document_anchored_comments), and that target's " +
			"open test (state = 'open', not resolved); each piece it formats in is a fixed fragment of those targets"},
	// Reached through s.queryFrom(ctx) under context.Background() (sweepUnrecordedMarks,
	// docs/marks.go), which answers the pool.
	"docs.Service.recordedMarkRefs": {"internal/dispatch/docs/marks.go:641",
		"recordedMarksQuery(target) formats one select of anchor and a mark type from asks or comments, one of the " +
			"two anchorTargets, under anchoredOn's anchor test, whose id test reads the ids that target's stable owner " +
			"lookup answers; each piece it formats in is a fixed fragment of those targets"},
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
	// queryerStatements is every statement a keyed handler reaches through a store.Queryer, by the
	// function that makes it: the guard's proof that it sees them.
	queryerStatements map[string]int
	// transactionStatements is each of queryerStatements whose every source the trace finds is a
	// transaction, which the guard leaves.
	transactionStatements map[string]int
	// reads is the list of reviewed reads the guard leaves (keyedWriteGuardReads), and listedReads
	// is each listed function's statements the trace flags, which it left by the list.
	reads       map[string]keyedWriteRead
	listedReads map[string]int
	// carriers is every reached function that runs a statement whose SQL is one of its own
	// parameters, by that parameter's index: its callers name the SQL, and are read instead.
	// carrierReads is whether a caller's SQL the guard cannot read is refused there: always for a
	// statement on a pool, and for one through a store.Queryer where the trace finds a pool.
	carriers     map[*types.Func]int
	carrierReads map[*types.Func]bool
	// parameters is every parameter of a declared function, by its variable: what a store.Queryer
	// parameter is traced back through to the arguments its callers hand it.
	parameters map[*types.Var]guardParameter
	// sites is every call a reached function makes, by the declared function it runs; stores is
	// every value a reached function assigns to a variable or a field, or writes into a struct
	// literal's field, by that variable; ownerRules is the handle parameter of each rule a reached
	// function hands store.AsOwnerIn, with that call (traceOwnerHandles).
	sites      map[*types.Func][]guardCall
	stores     map[*types.Var][]guardStore
	ownerRules map[*types.Var]guardStore
	// tracing is each rule handle whose source handleSources is tracing now, so a source that
	// leads back to its own handle ends rather than recursing.
	tracing map[*types.Var]bool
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

// guardCall is one call a reached function, fn, makes, and shift, how many of its arguments come
// before the first parameter of the function it runs: one for a method expression
// ((*T).M(x, …)), whose first argument is the receiver, none otherwise.
type guardCall struct {
	fn    *lockFunction
	call  *ast.CallExpr
	shift int
}

// guardStore is one value a reached function, fn, hands on: value, or where result is not
// negative, that result of the call value is.
type guardStore struct {
	fn     *lockFunction
	value  ast.Expr
	result int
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
			bodies[strings.ToLower(definition[1])] = sourcetest.SQLWhitespace.ReplaceAllString(strings.ToLower(definition[2]), " ")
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
// read-only. A statement whose SQL it cannot read at all is refused too, since it cannot be told
// from a write. keyedWriteGuardStops and keyedWriteGuardAllowed name, with their reasons, what it
// leaves.
//
// A statement sent through a store.Queryer, the module's shared read interface, is judged by what
// the guard traces it is handed (queryerSources, poolStatementReceivers says how): left where
// every source is a transaction, a write the guard reads refused anywhere else, and a statement
// whose SQL it cannot read refused where a pool is among the sources, unless keyedWriteGuardReads
// lists its function. The failure names every refused statement with the pool source the trace
// followed, and every listed function the trace flags no statement of.
//
// The subtests hold the guard to that over a planted module (plantedKeyedWriteSources), each
// control one handler's statement:
//   - refused: a write on store.AsOwnerIn's handle on a pool, on that handle handed on through a
//     parameter, and on the handle of a source the guard cannot follow; a write through a
//     store.Queryer a handler hands the pool; and a statement whose SQL the guard cannot read,
//     through a store.Queryer handed the pool, through a field a constructor stored the pool in,
//     and through a call that may answer the pool, its function unlisted;
//   - left: a write through a store.Queryer that is the route's transaction, as the keyed result
//     route makes its row (specresults.Insert, spec_results.go), a write on the handle of
//     AsOwnerIn handed that transaction, and a listed read through a store.Queryer handed the
//     pool.
func TestEveryKeyedWriteCommitsInsideATransactionTheMarkHooks(t *testing.T) {
	t.Parallel()
	planted := plantedKeyedWriteGraph(t)
	const (
		refusedWrite = "refused, a write"
		refusedRead  = "refused, its SQL unread"
		inATx        = "left, the route's transaction's"
		listed       = "left, a listed read"
	)
	for _, control := range []struct {
		name, handler string
		// statement is the function that makes the planted statement: a declared function, or a
		// function literal declared in it.
		statement string
		want      string
	}{
		{"a write on the owner handle of a pool is refused", "api.server.writeOnTheOwnerHandle", "api.server.writeOnTheOwnerHandle", refusedWrite},
		{"a write on the owner handle handed on through a parameter is refused", "api.server.writeThroughAHelper", "api.insertPlanted", refusedWrite},
		{"a write on the owner handle of a source the guard cannot follow is refused", "api.server.writeOnAnUnfollowedSource", "api.server.writeOnAnUnfollowedSource", refusedWrite},
		{"a write through a store.Queryer handed the pool is refused", "api.server.writeThroughThePool", "api.insertThrough", refusedWrite},
		{"an unread statement through a store.Queryer handed the pool is refused", "api.server.readBuiltThroughThePool", "api.readBuilt", refusedRead},
		{"an unread statement through a field holding the pool is refused", "api.server.readThroughAField", "api.reader.read", refusedRead},
		{"an unread statement through a call that may answer the pool is refused", "api.server.readFromAnAnswer", "api.server.readFromAnAnswer", refusedRead},
		{"a write through a store.Queryer that is the route's transaction is left", "api.server.recordResult", "specresults.Insert", inATx},
		{"a write on the owner handle of the route's transaction is left", "api.server.writeOnTheOwnerHandleInATransaction", "api.server.writeOnTheOwnerHandleInATransaction", inATx},
		{"a listed read through a store.Queryer handed the pool is left", "api.server.readListedThroughThePool", "api.readListed", listed},
	} {
		t.Run(control.name, func(t *testing.T) {
			handler := planted.named[control.handler]
			if handler == nil {
				t.Fatalf("the planted module declares no %s", control.handler)
			}
			guard := keyedWriteGuardOver(planted, nil, plantedKeyedWriteReads)
			guard.walk(handler)
			offences := guard.offences()
			refused := func(why string) bool {
				return slices.ContainsFunc(offences, func(offence keyedWriteOffence) bool {
					return namesFunction(offence.function, control.statement) && strings.Contains(offence.why, why)
				})
			}
			count := func(counts map[string]int) int {
				total := 0
				for function, n := range counts {
					if namesFunction(function, control.statement) {
						total += n
					}
				}
				return total
			}
			var held bool
			switch control.want {
			case refusedWrite:
				held = refused("a bare write: insert into planted")
			case refusedRead:
				held = refused("whose SQL the guard cannot read")
			case inATx:
				held = len(offences) == 0 && count(guard.transactionStatements) > 0
			case listed:
				held = len(offences) == 0 && count(guard.listedReads) > 0
			}
			if !held {
				t.Errorf("the guard does not give the planted statement in %s the answer %q: offences %v, the transaction's %v, listed reads %v",
					control.statement, control.want, offences, guard.transactionStatements, guard.listedReads)
			}
		})
	}

	guard := newKeyedWriteGuard(t)
	var offences []string
	for _, offence := range guard.offences() {
		offences = append(offences, offence.at+" in "+offence.function+": "+offence.why)
	}
	slices.Sort(offences)
	offences = slices.Compact(offences)
	var stale []string
	for _, function := range slices.Sorted(maps.Keys(guard.reads)) {
		if guard.listedReads[function] == 0 {
			stale = append(stale, function+" (listed at "+guard.reads[function].at+")")
		}
	}
	if len(offences) > 0 || len(stale) > 0 {
		t.Fatalf("a keyed write route reaches a write outside the transactions the commit mark hooks:\n\t%s\n"+
			"Make the write inside a transaction of the shared pool (s.begin, store.Pool.Begin): its commit "+
			"step marks the request's Idempotency-Key committed with the write, which is what answers a "+
			"repeat after a crash KEY_COMMITTED rather than making the write a second time. A statement "+
			"whose SQL the guard cannot read is named with a constant, or, where every text it builds only "+
			"reads, its function is listed in keyedWriteGuardReads with why.\n"+
			"keyedWriteGuardReads lists functions the trace flags no statement of, which come off the list:\n\t%s",
			strings.Join(offences, "\n\t"), strings.Join(stale, "\n\t"))
	}
}

// namesFunction reports whether name, a function the guard reads, is function or a function
// literal declared in it.
func namesFunction(name, function string) bool {
	return name == function || (strings.HasPrefix(name, "the function literal at ") && strings.HasSuffix(name, " in "+function))
}

// plantedKeyedWriteReads is the list of reviewed reads the subtests run the guard with: the one
// planted read through a store.Queryer handed the pool that the guard leaves.
var plantedKeyedWriteReads = map[string]keyedWriteRead{
	"api.readListed": {"planted/api/planted.go", "selectFrom answers one select of id from the table it is handed"},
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

func (s *server) writeThroughThePool(ctx any) { _ = insertThrough(ctx, s.pool) }

func insertThrough(ctx any, q store.Queryer) error {
	return q.QueryRow(ctx, "insert into planted (id) values (5)").Scan()
}

func selectFrom(table string) string { return "select id from " + table }

func (s *server) readBuiltThroughThePool(ctx any) { _ = readBuilt(ctx, s.pool, "planted") }

func readBuilt(ctx any, q store.Queryer, table string) error {
	return q.QueryRow(ctx, selectFrom(table)).Scan()
}

func (s *server) readListedThroughThePool(ctx any) { _ = readListed(ctx, s.pool, "planted") }

func readListed(ctx any, q store.Queryer, table string) error {
	return q.QueryRow(ctx, selectFrom(table)).Scan()
}

type reader struct{ q store.Queryer }

func newReader(q store.Queryer) *reader { return &reader{q: q} }

func (r *reader) read(ctx any, table string) error {
	return r.q.QueryRow(ctx, selectFrom(table)).Scan()
}

func (s *server) readThroughAField(ctx any) { _ = newReader(s.pool).read(ctx, "planted") }

func (s *server) queryer() store.Queryer {
	if s.reader != nil {
		return s.reader
	}
	return s.pool
}

func (s *server) readFromAnAnswer(ctx any) {
	_ = s.queryer().QueryRow(ctx, selectFrom("planted")).Scan()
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
	constants, err := sourcetest.StringConstants(modules.sources)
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
	if !guard.reaches("specresults.Insert") || guard.transactionStatements["specresults.Insert"] == 0 {
		t.Errorf("the guard does not leave specresults.Insert's write as the keyed result route's transaction's "+
			"(reached %t, statements left as the transaction's %d)", guard.reaches("specresults.Insert"), guard.transactionStatements["specresults.Insert"])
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
	writing, err := writingFunctions(graph.root)
	if err != nil {
		t.Fatalf("read the SQL functions the migrations define: %v", err)
	}
	guard := keyedWriteGuardOver(graph, writingCallOf(writing), keyedWriteGuardReads)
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
// call of a SQL function that writes (writingCallOf), nil where there is none, and reads the list
// of reviewed reads it leaves (keyedWriteGuardReads).
func keyedWriteGuardOver(graph *lockGraph, writingCall *regexp.Regexp, reads map[string]keyedWriteRead) *keyedWriteGuard {
	guard := &keyedWriteGuard{
		graph: graph, objects: map[*lockFunction]*types.Func{}, routes: map[string]*lockFunction{},
		reached: map[*lockFunction]bool{}, poolStatements: map[string]int{}, queryerStatements: map[string]int{},
		transactionStatements: map[string]int{}, reads: reads, listedReads: map[string]int{},
		carriers: map[*types.Func]int{}, carrierReads: map[*types.Func]bool{}, parameters: map[*types.Var]guardParameter{},
		writingCall: writingCall,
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
		if source.File.Name.Name != "api" || strings.HasSuffix(source.Path, "_test.go") {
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
			pattern, readable := sourcetest.LiteralText(columns["Pattern"], "api", graph.constants)
			if !readable {
				t.Errorf("%s holds a %s %s whose pattern the guard cannot read", source.Path, method, kind)
				return
			}
			if kind == "routeRow" {
				add(source.Path, method, columns["Handler"], true, "/api/v1"+pattern, "/api/v2"+pattern)
				return
			}
			patterns := []string{pattern}
			if hook, ok := columns["TestHook"].(*ast.Ident); ok && hook.Name == "true" {
				patterns = append(patterns, testHookV2Pattern(pattern))
			}
			add(source.Path, method, columns["Handler"], false, patterns...)
		}
		ast.Inspect(source.File, func(node ast.Node) bool {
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

// offences reads every reached function's own bare pool statements and its statements through a
// store.Queryer, each judged by what the trace finds it is handed (queryerSources), then the SQL
// each caller of a carrier names.
func (g *keyedWriteGuard) offences() []keyedWriteOffence {
	g.traceOwnerHandles()
	var offences []keyedWriteOffence
	refuse := func(fn *lockFunction, call ast.Node, why string) {
		if _, allowed := keyedWriteGuardAllowed[fn.name]; !allowed {
			offences = append(offences, keyedWriteOffence{g.graph.line(fn.source, call), fn.name, why})
		}
	}
	// An unreadable statement through a request queryer can be a write too.
	judge := func(fn *lockFunction, call ast.Node, sql ast.Expr, what string, reads bool, handed string) {
		text, known := sourcetest.LiteralText(sql, fn.pkg, g.graph.constants)
		statement := sourcetest.SQLWhitespace.ReplaceAllString(strings.ToLower(text), " ")
		switch {
		case !known && reads:
			refuse(fn, call, "a bare "+what+" whose SQL the guard cannot read, so cannot tell from a write"+handed+": name it with a constant")
		case known && g.writes(statement):
			refuse(fn, call, "a bare write: "+statement+handed)
		}
	}
	// send judges the statement call sends, or, where its SQL is a parameter, makes its function a
	// carrier whose callers' SQL is judged instead.
	send := func(fn *lockFunction, call *ast.CallExpr, what string, reads bool, handed string) {
		if carrier, index, carried := g.parameter(fn, call.Args[1]); carried {
			g.carriers[carrier] = index
			g.carrierReads[carrier] = g.carrierReads[carrier] || reads
			return
		}
		judge(fn, call, call.Args[1], what, reads, handed)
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
				if receiver != sharedReadInterface {
					g.poolStatements[fn.name]++
					send(fn, call, what, true, "")
					continue
				}
				g.queryerStatements[fn.name]++
				sources := g.queryerSources(fn, call)
				switch {
				case sources.transactionOnly():
					g.transactionStatements[fn.name]++
				case sources.pool == "":
					send(fn, call, what, false, " (the trace finds no transaction for every source of its store.Queryer)")
				case g.listedRead(fn, call.Args[1]):
					g.listedReads[fn.name]++
				default:
					send(fn, call, what, true, " (the trace follows a pool into its store.Queryer from "+sources.pool+")")
				}
			}
		}
	}
	for fn := range g.reached {
		for _, call := range ownCalls(fn) {
			for _, callee := range g.graph.callees(call) {
				carrier := g.objects[callee]
				index, carries := g.carriers[carrier]
				if carries && index < len(call.Args) {
					judge(fn, call, call.Args[index], "statement for "+callee.name, g.carrierReads[carrier], "")
				}
			}
		}
	}
	return offences
}

// listedRead reports whether fn's statement of sql is one keyedWriteGuardReads leaves: fn is
// listed, and the statement's SQL is fn's own, which the guard cannot read.
func (g *keyedWriteGuard) listedRead(fn *lockFunction, sql ast.Expr) bool {
	if _, listed := g.reads[fn.name]; !listed {
		return false
	}
	if _, _, carried := g.parameter(fn, sql); carried {
		return false
	}
	_, known := sourcetest.LiteralText(sql, fn.pkg, g.graph.constants)
	return !known
}

// traceOwnerHandles reads off every reached function what queryerSources follows: each call of a
// declared function (sites), each value assigned or written into a struct literal's field
// (stores), and each rule handed store.AsOwnerIn with the store.Queryer that call hands it
// (ownerRules).
func (g *keyedWriteGuard) traceOwnerHandles() {
	g.sites, g.stores = map[*types.Func][]guardCall{}, map[*types.Var][]guardStore{}
	g.ownerRules, g.tracing = map[*types.Var]guardStore{}, map[*types.Var]bool{}
	for fn := range g.reached {
		for _, call := range ownCalls(fn) {
			named, shift := g.namedCallee(call)
			if named == nil {
				continue
			}
			for _, target := range g.graph.funcTargets(named) {
				if object := g.objects[target]; object != nil {
					g.sites[object] = append(g.sites[object], guardCall{fn: fn, call: call, shift: shift})
				}
			}
			if named.Pkg() != nil && named.Pkg().Path()+"."+named.Name() == ownerRuleRunner && len(call.Args) == 3 {
				for _, handle := range g.ruleHandles(call.Args[2]) {
					g.ownerRules[handle] = guardStore{fn: fn, value: call.Args[1], result: -1}
				}
			}
		}
		g.storesOf(fn)
	}
}

// storesOf records in stores every value fn's own body, but no function literal inside it, hands
// a variable or a field: an assignment, a var declaration, and a struct literal's keyed field.
func (g *keyedWriteGuard) storesOf(fn *lockFunction) {
	record := func(target, value ast.Expr, result int) {
		var variable *types.Var
		switch t := ast.Unparen(target).(type) {
		case *ast.Ident:
			if defined, ok := g.graph.info.Defs[t].(*types.Var); ok {
				variable = defined
			} else {
				variable, _ = g.graph.info.Uses[t].(*types.Var)
			}
		case *ast.SelectorExpr:
			if selection, ok := g.graph.info.Selections[t]; ok {
				variable, _ = selection.Obj().(*types.Var)
			} else {
				variable, _ = g.graph.info.Uses[t.Sel].(*types.Var)
			}
		}
		if variable != nil {
			variable = variable.Origin()
			g.stores[variable] = append(g.stores[variable], guardStore{fn: fn, value: value, result: result})
		}
	}
	ast.Inspect(fn.body, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.FuncLit:
			return false
		case *ast.AssignStmt:
			switch {
			case len(n.Lhs) == len(n.Rhs):
				for index := range n.Lhs {
					record(n.Lhs[index], n.Rhs[index], -1)
				}
			case len(n.Rhs) == 1:
				for index := range n.Lhs {
					record(n.Lhs[index], n.Rhs[0], index)
				}
			}
		case *ast.ValueSpec:
			switch {
			case len(n.Names) == len(n.Values):
				for index, name := range n.Names {
					record(name, n.Values[index], -1)
				}
			case len(n.Values) == 1:
				for index, name := range n.Names {
					record(name, n.Values[0], index)
				}
			}
		case *ast.CompositeLit:
			for _, element := range n.Elts {
				pair, ok := element.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				if key, ok := pair.Key.(*ast.Ident); ok {
					if field, ok := g.graph.info.Uses[key].(*types.Var); ok && field.IsField() {
						g.stores[field.Origin()] = append(g.stores[field.Origin()], guardStore{fn: fn, value: pair.Value, result: -1})
					}
				}
			}
		}
		return true
	})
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

// queryerSource is what the trace finds a store.Queryer may be handed (queryerSources): whether a
// source is a transaction (pgx.Tx), where it found a pool or a connection ("<file>:<line>
// <expression>", the first in that order, "" where it found none), and whether it reached a
// source it cannot follow.
type queryerSource struct {
	transaction, unfollowed bool
	pool                    string
}

func (s queryerSource) union(other queryerSource) queryerSource {
	s.transaction = s.transaction || other.transaction
	s.unfollowed = s.unfollowed || other.unfollowed
	if other.pool != "" && (s.pool == "" || other.pool < s.pool) {
		s.pool = other.pool
	}
	return s
}

// transactionOnly reports whether every source the trace found is a transaction.
func (s queryerSource) transactionOnly() bool {
	return s.transaction && !s.unfollowed && s.pool == ""
}

// queryerSources is what the store.Queryer that call, a statement of fn, is sent through may be
// handed, traced back through the handler's reach:
//   - a value of pgx.Tx's type is a transaction, and one of a pool's or a connection's type
//     (poolStatementReceivers) is a pool;
//   - a parameter of a declared function is what each reached call of it hands that parameter,
//     and a source the trace cannot follow where no reached call is found;
//   - a variable or a field is each value a reached function stores in it (stores);
//   - a call's answer is what the called function's returns answer;
//   - the handle of a rule handed store.AsOwnerIn is what that call hands AsOwnerIn, a pool where
//     the trace cannot follow that;
//   - anything else is a source the trace cannot follow.
func (g *keyedWriteGuard) queryerSources(fn *lockFunction, call *ast.CallExpr) queryerSource {
	selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return queryerSource{unfollowed: true}
	}
	return g.sourcesOf(fn, selector.X, map[types.Object]bool{})
}

// sourcesOf is queryerSources for value, an expression of fn, seen holding the variables and the
// functions already followed.
func (g *keyedWriteGuard) sourcesOf(fn *lockFunction, value ast.Expr, seen map[types.Object]bool) queryerSource {
	switch name := namedTypeOf(g.typeOf(value)); {
	case name == poolTransaction:
		return queryerSource{transaction: true}
	case name != sharedReadInterface && poolStatementReceivers[name]:
		return queryerSource{pool: g.graph.line(fn.source, value) + " " + types.ExprString(value)}
	}
	switch v := ast.Unparen(value).(type) {
	case *ast.Ident:
		if variable, ok := g.graph.info.Uses[v].(*types.Var); ok {
			return g.variableSources(variable, seen)
		}
	case *ast.SelectorExpr:
		if selection, ok := g.graph.info.Selections[v]; ok {
			if field, ok := selection.Obj().(*types.Var); ok && selection.Kind() == types.FieldVal {
				return g.variableSources(field, seen)
			}
		} else if variable, ok := g.graph.info.Uses[v.Sel].(*types.Var); ok {
			return g.variableSources(variable, seen)
		}
	case *ast.CallExpr:
		return g.resultSources(v, 0, seen)
	}
	return queryerSource{unfollowed: true}
}

// variableSources is sourcesOf for a variable or a field: what a rule's handle is handed, what
// each reached call hands a parameter, and each value stored in it.
func (g *keyedWriteGuard) variableSources(variable *types.Var, seen map[types.Object]bool) queryerSource {
	variable = variable.Origin()
	if seen[variable] {
		return queryerSource{}
	}
	seen[variable] = true
	var found queryerSource
	followed := false
	if rule, handle := g.ownerRules[variable]; handle {
		followed = true
		found = found.union(g.handleSources(variable, rule))
	}
	if parameter, declared := g.parameters[variable]; declared {
		followed = true
		sites := g.sites[parameter.function]
		if len(sites) == 0 {
			found.unfollowed = true
		}
		for _, site := range sites {
			if argument := site.argument(parameter.index); argument != nil {
				found = found.union(g.sourcesOf(site.fn, argument, seen))
			} else {
				found.unfollowed = true
			}
		}
	}
	for _, stored := range g.stores[variable] {
		followed = true
		if stored.result < 0 {
			found = found.union(g.sourcesOf(stored.fn, stored.value, seen))
		} else if call, ok := ast.Unparen(stored.value).(*ast.CallExpr); ok {
			found = found.union(g.resultSources(call, stored.result, seen))
		} else {
			found.unfollowed = true
		}
	}
	if !followed {
		found.unfollowed = true
	}
	return found
}

// handleSources is what the rule handed store.AsOwnerIn runs on through handle: what that call,
// rule, hands AsOwnerIn, traced on its own, and a pool where the trace cannot follow it, since
// AsOwnerIn runs the rule on a pool's handle there.
func (g *keyedWriteGuard) handleSources(handle *types.Var, rule guardStore) queryerSource {
	if g.tracing[handle] {
		return queryerSource{}
	}
	g.tracing[handle] = true
	defer delete(g.tracing, handle)
	handed := g.sourcesOf(rule.fn, rule.value, map[types.Object]bool{})
	if handed.unfollowed {
		handed = handed.union(queryerSource{pool: g.graph.line(rule.fn.source, rule.value) + " " +
			types.ExprString(rule.value) + ", which store.AsOwnerIn is handed and the trace cannot follow"})
	}
	return handed
}

// resultSources is sourcesOf for result index of call: each return of the declared function call
// runs, and a source the trace cannot follow for a call of an interface method or of a function
// whose body the graph does not hold.
func (g *keyedWriteGuard) resultSources(call *ast.CallExpr, index int, seen map[types.Object]bool) queryerSource {
	named, _ := g.namedCallee(call)
	if named == nil {
		return queryerSource{unfollowed: true}
	}
	named = named.Origin()
	body := g.graph.declared[named]
	if body == nil {
		return queryerSource{unfollowed: true}
	}
	if seen[named] {
		return queryerSource{}
	}
	seen[named] = true
	results := named.Signature().Results().Len()
	found, returned := queryerSource{}, false
	ast.Inspect(body.body, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			returned = true
			switch {
			case len(n.Results) == results && index < results:
				found = found.union(g.sourcesOf(body, n.Results[index], seen))
			case len(n.Results) == 1:
				if inner, ok := ast.Unparen(n.Results[0]).(*ast.CallExpr); ok {
					found = found.union(g.resultSources(inner, index, seen))
				} else {
					found.unfollowed = true
				}
			default:
				found.unfollowed = true
			}
		}
		return true
	})
	if !returned {
		found.unfollowed = true
	}
	return found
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
