package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

// heldReplayRig is a server beside an earlier build, one issue of it whose row the test holds as
// that build's writer does, and a made-up route on the chain every row of the route table is
// mounted behind (routeHandler): a row of the table, POST /api/v1/issues/{key}/comments, with its
// handler replaced by one of the test's.
type heldReplayRig struct {
	served   *server
	database *store.Store
	issueKey string
	holder   pgx.Tx
}

// newHeldReplayRig stands the rig up with the issue's row held.
func newHeldReplayRig(t *testing.T) *heldReplayRig {
	t.Helper()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{settle: 0, store: earlierBuildStore(t)})
	issue := createInteractionIssue(t, handler, "LOCK", "A made-up route's issue", "A spec.\n")
	awaitTheGateFree(t, database, issue.PrimaryArtifactID)
	holder, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(context.Background(), rowWaitStatements[store.OwnerIssue], []string{issue.Key}); err != nil {
		t.Fatalf("hold the issue's row as an earlier build's writer does: %v", err)
	}
	return &heldReplayRig{served: served, database: database, issueKey: issue.Key, holder: holder}
}

// mount is the made-up route serving handle, and send sends it a comment of the issue.
func (rig *heldReplayRig) mount(t *testing.T, handle http.HandlerFunc) http.Handler {
	t.Helper()
	table := rig.served.routes()
	index := slices.IndexFunc(table, func(route apiRoute) bool {
		return route.Method == http.MethodPost && route.Pattern == "/api/v1/issues/{key}/comments"
	})
	if index < 0 {
		t.Fatal("the table has no row POST /api/v1/issues/{key}/comments")
	}
	route := table[index]
	route.Handler = handle
	mux := http.NewServeMux()
	mux.HandleFunc(route.Method+" "+route.Pattern, rig.served.routeHandler(route))
	return mux
}

func (rig *heldReplayRig) send(t *testing.T, handler http.Handler) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+rig.issueKey+"/comments", map[string]any{"body": "A comment."}, "alice")
}

// heldAttempt is a held attempt on the rig's issue: its transaction holds the issue's owner, whose
// owner call meets the held row busy and answers the busy (store.HoldRowsBusy), after which the
// transaction rolls back; once the row is free it commits and answers nil.
func (rig *heldReplayRig) heldAttempt(ctx context.Context) error {
	tx, err := rig.served.beginHolding(ctx, issueOwner(rig.issueKey).hold())
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := store.LockOwner(ctx, tx, store.IssueOwner(rig.issueKey)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// A held attempt whose busy comes after its request committed a transaction is answered as it is
// today, 500 INTERNAL at once, and not run again: the request's commit could not be undone by a
// replay (store.CommittedSince). The replay is refused with an ERROR line naming the handler's call,
// so the route can be given a retry of its own. The same handler without its commit first is run
// again once the row is free and answers 200, which is what the commit guard alone takes away.
func TestAHeldBusyAfterACommitIsAnsweredAsItStandsAndNotRunAgain(t *testing.T) {
	// Not parallel: it replaces the default logger (logtest.SetDefault).
	logs := &logtest.Recorder{}
	logtest.SetDefault(t, logs)
	rig := newHeldReplayRig(t)
	for _, row := range []struct {
		name         string
		commitsFirst bool
	}{
		{"a commit before the busy", true},
		{"no commit before the busy", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			var runs atomic.Int32
			handler := rig.mount(t, func(w http.ResponseWriter, r *http.Request) {
				runs.Add(1)
				if row.commitsFirst {
					tx, err := rig.served.begin(r.Context())
					if err == nil {
						err = tx.Commit(r.Context())
					}
					if err != nil {
						rig.served.writeHandlerError(w, r, err)
						return
					}
				}
				if err := rig.heldAttempt(r.Context()); err != nil {
					rig.served.writeHandlerError(w, r, err)
					return
				}
				WriteJSON(w, http.StatusOK, map[string]string{"ok": "written"})
			})
			if row.commitsFirst {
				answer := rig.send(t, handler)
				if answer.Code != http.StatusInternalServerError || runs.Load() != 1 {
					t.Fatalf("the request answered status=%d body=%s after %d runs while the row was held, want 500 after one run",
						answer.Code, answer.Body.String(), runs.Load())
				}
				refused := 0
				for _, record := range logs.Records() {
					if record.Level != slog.LevelError || !strings.Contains(record.Message, "after the request committed a transaction") {
						continue
					}
					refused++
					var site string
					record.Attrs(func(attribute slog.Attr) bool {
						if attribute.Key == "site" {
							site = attribute.Value.String()
						}
						return true
					})
					if !strings.HasPrefix(site, "api.TestAHeldBusyAfterACommitIsAnsweredAsItStandsAndNotRunAgain") {
						t.Errorf("the refused replay's line names site %q, want the test's handler", site)
					}
				}
				if refused != 1 {
					t.Fatalf("%d ERROR lines refused the replay, want one", refused)
				}
				return
			}
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- rig.send(t, handler) }()
			storetest.WaitForStatementBehind(t, rig.database, rig.holder, rowWaitStatements[store.OwnerIssue])
			if err := rig.holder.Rollback(context.Background()); err != nil {
				t.Fatal(err)
			}
			answer := testwait.Receive(t, "the replayed request's answer once the row was given back", answered)
			if answer.Code != http.StatusOK || runs.Load() != 2 {
				t.Fatalf("the request answered status=%d body=%s after %d runs, want 200 after a second run", answer.Code, answer.Body.String(), runs.Load())
			}
		})
	}
}

// A busy another operation met, carried in the error chain of this request's own failure - a
// document room's failure keeps its cause - is no busy of this request's (store.BusyOf): the
// request is answered at once, 500 INTERNAL, and not run again, though the row that busy names is
// still held.
func TestAForeignBusyInTheErrorChainIsAnsweredAndNotRunAgain(t *testing.T) {
	// Not parallel: it holds a row its own handler meets.
	rig := newHeldReplayRig(t)
	foreign := rig.heldAttempt(poolguard.WithTransactionTracking(context.Background()))
	var busy *store.HoldRowsBusy
	if !errors.As(foreign, &busy) {
		t.Fatalf("the other operation's held attempt answered %v, want a busy row", foreign)
	}
	var runs atomic.Int32
	handler := rig.mount(t, func(w http.ResponseWriter, r *http.Request) {
		runs.Add(1)
		rig.served.writeHandlerError(w, r, fmt.Errorf("the document's room failed: %w", foreign))
	})
	answer := rig.send(t, handler)
	if answer.Code != http.StatusInternalServerError || runs.Load() != 1 {
		t.Fatalf("the request answered status=%d body=%s after %d runs, want 500 after one run", answer.Code, answer.Body.String(), runs.Load())
	}
}

// heldCensusServer, while a row of the held-route census runs (heldCensusRun), sets the options of
// every test server the row builds; nil otherwise. buildTestServer reads it.
var heldCensusServer func(testing.TB, *testServerOptions)

// heldCensusRow is one route of the census of held routes: how its census table names it and how
// to ready its request (lockedItemWrite.call, on a handler of one connection).
type heldCensusRow struct {
	route string
	ready func(t *testing.T) lockedItemWrite
}

// heldReplaySeams are the census's routes that commit a transaction, or call another service, and
// then make another held attempt in the same request, by route as the census names them, each with
// why its busy never reaches the request's replay (replayHeldBusy): the attempt retries itself
// (store.RetryHeld), or its error is never the request's answer. A replay after that commit, or
// that call, would make the request's write or its call twice. Every other route of the census
// tries its rows before it commits anything, which
// TestEveryHeldRouteOfTheCensusTriesItsRowsBeforeItCommits keeps true.
var heldReplaySeams = map[string]string{
	"PATCH /api/v1/issues/{key} naming a repository (patchIssue, prepareWithdrawal)":      "the close's ask sweep after the commit (sweepClosedIssueAsks), whose error is logged and never answered; it does not retry itself yet (issue_ask_lifecycle.go, Projection's)",
	"POST /api/v1/comments/{id}/deliveries (claimCommentDeliveryAttempt)":                 "the settle after the claim's commit and the send (settleDeliveryAttempt)",
	"POST /api/v1/messages/{id}/deliveries (recordPendingMessageDelivery)":                "the settle after the claim's commit and the send (settleDeliveryAttempt)",
	"POST /api/v1/agents/{session_id}/messages (createAgentMessage, createStoredMessage)": "the claim and the settle after the message's commit (deliverMessageResuming, settleDeliveryAttempt)",
	"the issue message route":                         "the claim and the settle after the message's commit (deliverMessageResuming, settleDeliveryAttempt)",
	"POST /api/v1/broadcasts (writeBroadcast)":        "each recipient's claim and settle after the broadcast's commit (deliverMessageResuming, settleDeliveryAttempt)",
	"the status change route (changeIssueStatusFrom)": "each step after the plan, and the finish after the steps' commits (writeIssueAgainOnStale, statusChangeRun.finish)",
}

// heldCensusNotDriven are the census's routes no row drives beside an earlier build, by route,
// with why and what covers them instead.
var heldCensusNotDriven = map[string]string{
	"POST /api/v2/agents/{session_id}/interrupts (createAgentInterrupt)":                                                           "needs the agent stream relay; its held attempt comes after the stop request and retries itself (recordWithdrawals, TestEverySeamBesideAnEarlierBuildWaitsForTheBusyRowOutsideItsTransaction/D)",
	"DELETE /api/v1/issues/{key}/subscribers/{session_id} and its v2 and document twins (unsubscribeSession)":                      "needs a listener holding the session's interest; its second held attempt comes after a commit and the listener's Unsubscribe and retries itself (completeSubscriptionRemoval, .../E)",
	"PATCH /api/v1/issues/{key} naming rank between equal neighbours (patchIssue, boardrank.WriteRun)":                             equalMoveBesideAnEarlierBuild,
	"PATCH /api/v1/issues/{key} naming rank between equal neighbours and done (patchIssue, prepareWithdrawal, boardrank.WriteRun)": equalMoveBesideAnEarlierBuild,
}

// equalMoveBesideAnEarlierBuild is why the census drives neither move between equal neighbours: the
// earlier build it runs beside registers no rank lock order, so such a move takes no owner row.
const equalMoveBesideAnEarlierBuild = "beside an earlier build it answers 409 RANK_CONTENDED before any lock and writes nothing " +
	"(boardrank.ProbeOlderRelease, TestAnEqualMoveRefusedBesideAnEarlierReleaseSettlesNothingOfAClose); " +
	"its waits beside no earlier build are TestABoardMoveWaitsForTheLocksOfItsPlanOutsideItsTransaction's"

// heldReplayCensus is the census: every row of the route tables that drive a route's request on a
// handler of one connection, and the routes of the owner-wait rows, but the uploads, which no
// replay runs (replayHeldBusy), and the routes heldCensusNotDriven names. A route two tables drive
// is one row.
func heldReplayCensus() []heldCensusRow {
	var rows []heldCensusRow
	seen := map[string]bool{}
	add := func(route string, ready func(t *testing.T) lockedItemWrite) {
		if fields := strings.Fields(route); len(fields) >= 2 && keyedUploads[fields[0]+" "+fields[1]] {
			return
		}
		if strings.Contains(route, "(storeArtifact") || strings.Contains(route, "(uploadAgentArtifact") {
			return
		}
		if _, skipped := heldCensusNotDriven[route]; skipped || seen[route] {
			return
		}
		seen[route] = true
		rows = append(rows, heldCensusRow{route: route, ready: ready})
	}
	for _, row := range routeOwnerLockTable {
		add(row.route, func(t *testing.T) lockedItemWrite { return row.ready(t, routeFixture{}) })
	}
	for _, row := range routeXidWindowTable {
		add(row.route, func(t *testing.T) lockedItemWrite {
			spec, _ := xidSpec(1)
			return row.ready(t, routeFixture{spec: spec})
		})
	}
	for _, row := range itemRowLockTable {
		if strings.HasSuffix(row.name, "route") || strings.HasSuffix(row.name, "hand-back") {
			add(row.name, row.ready)
		}
	}
	for _, row := range []heldCensusRow{
		{"the result retraction route (retractCheckResultAs)", readyHeldResultRetraction},
		{"the plan record route (putIssuePlanFrom)", readyHeldPlanRecord},
		{"the step record route (writeIssueStep)", readyHeldStepRecord},
		{"the decision keep route (writeDecisionKeep)", readyHeldDecisionKeep},
		{"the premortem convert route (convertPremortemRoute)", readyHeldPremortemConvert},
		{"the mention reply callback (answerCommentDelivery)", readyCommentReply},
		{"the session reply callback (answerMessageDelivery)", readySessionReply},
		{"the pointer retarget route (writePointer)", readyHeldPointerRetarget},
		{"the issue create naming an imported GitHub issue (respondWithExistingExternalIssue)", readyHeldExistingExternalIssue},
		{"the status change route (changeIssueStatusFrom)", readyCensusStatusChange},
	} {
		add(row.route, row.ready)
	}
	return rows
}

// readyCensusStatusChange is a status change of an issue with a child that include_children moves,
// so the call plans under its owner locks, runs two steps and finishes with a comment on the issue.
func readyCensusStatusChange(t *testing.T) lockedItemWrite {
	t.Helper()
	fixture := newItemRowFixture(t, testServerOptions{}, "A status change in the census", "A spec.\n")
	child := dispatchRequest(t, fixture.handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "LOCK", "title": "A child it moves", "parent": fixture.issueKey, "force": true,
	}, "alice")
	if child.Code != http.StatusCreated {
		t.Fatalf("create the child: status=%d body=%s", child.Code, child.Body.String())
	}
	keys := []string{fixture.issueKey, decodeBody[model.Issue](t, child).Key}
	if _, err := fixture.database.Pool.Exec(context.Background(), `update issues set status = 'todo' where key = any($1::text[])`, keys); err != nil {
		t.Fatalf("set the issue and its child to todo: %v", err)
	}
	return fixture.routeWrite(t, "the statuses", func(handler http.Handler) *httptest.ResponseRecorder {
		return dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+fixture.issueKey+"/status-change",
			map[string]any{"status": "backlog", "include_children": true}, "alice")
	}, func(t *testing.T, answer *httptest.ResponseRecorder) {
		if answer.Code != http.StatusOK {
			t.Fatalf("the status change: status=%d body=%s", answer.Code, answer.Body.String())
		}
	})
}

// The census of held routes, run beside an earlier build: each route's request is sent once, with
// no row held, on a handler of one connection, and every statement that request makes on that
// connection is traced (heldAttemptTracer). A held owner call beside an earlier build tries the
// owner's row (`skip locked`); a commit is a COMMIT of a transaction that wrote, or a write run
// alone on the pool. A route whose busy could reach the request's replay after it committed would
// meet the commit guard and answer 500 where it answers 200 today, so every route of the census
// must try each of its rows before it commits anything, but the routes heldReplaySeams names, whose
// later attempts retry themselves. A route that commits first and is not named there fails, and so
// does a route named there by a name no row drives, and a census in which no route made a held row
// try at all, which judged nothing.
func TestEveryHeldRouteOfTheCensusTriesItsRowsBeforeItCommits(t *testing.T) {
	// Not parallel: heldCensusServer is the package's, and a parallel test's server would read it.
	driven := map[string]bool{}
	census := heldReplayCensus()
	ran, tried := 0, 0
	for _, row := range census {
		driven[row.route] = true
		t.Run(row.route, func(t *testing.T) {
			ran++
			if heldCensusRun(t, row) > 0 {
				tried++
			}
		})
	}
	if ran == len(census) && tried == 0 {
		t.Errorf("no route of the census's %d made a held row try beside an earlier build, so the census judged none of them", ran)
	}
	for route := range heldReplaySeams {
		if !driven[route] {
			t.Errorf("heldReplaySeams names %q, which no row of the census drives", route)
		}
	}
	for route, why := range heldCensusNotDriven {
		t.Logf("not driven: %s: %s", route, why)
	}
}

// heldCensusRun drives row beside an earlier build, judges what its request traced, and answers
// how many held row tries the request made.
func heldCensusRun(t *testing.T, row heldCensusRow) int {
	t.Helper()
	tracer := &heldAttemptTracer{}
	heldCensusServer = func(t testing.TB, options *testServerOptions) {
		if options.store == nil {
			options.store = earlierBuildStore(t)
		}
		if options.tracer == nil {
			options.tracer = tracer
		}
	}
	defer func() { heldCensusServer = nil }()
	write := row.ready(t)
	heldCensusServer = nil
	tracer.record(write.pid)
	answer := write.call()
	statements := tracer.stop()
	write.wrote(t)
	verdict := heldAttemptsOf(statements)
	t.Logf("%s answered %s: %d statements, %d held row tries, first commit %q", row.route, answer, len(statements), verdict.tries, verdict.commit)
	if verdict.tries == 0 {
		t.Logf("%s made no held row try beside an earlier build: no busy reaches it", row.route)
		return 0
	}
	if len(verdict.after) == 0 {
		return verdict.tries
	}
	if seam, named := heldReplaySeams[row.route]; named {
		t.Logf("%s tries %d rows after its commit %q; they retry themselves: %s", row.route, len(verdict.after), verdict.commit, seam)
		return verdict.tries
	}
	t.Errorf("%s committed %q and then tried rows %q: a busy there would reach the request's replay after its commit and be answered 500. Give that attempt a retry of its own (store.RetryHeld) and name the route in heldReplaySeams",
		row.route, verdict.commit, verdict.after)
	return verdict.tries
}

// heldAttemptTracer records, while it records, every statement one backend runs under a request's
// context (routeName), batch statements one by one, with the command tag each answered.
type heldAttemptTracer struct {
	mu         sync.Mutex
	pid        uint32
	recording  bool
	statements []heldTracedStatement
}

// heldTracedStatement is one statement the tracer saw: its SQL and its command tag.
type heldTracedStatement struct {
	sql string
	tag pgconn.CommandTag
}

type tracedStatementKey struct{}

func (x *heldAttemptTracer) record(pid uint32) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.pid, x.recording, x.statements = pid, true, nil
}

func (x *heldAttemptTracer) stop() []heldTracedStatement {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.recording = false
	return slices.Clone(x.statements)
}

// start appends sql as the next statement when conn is the recorded backend and ctx a request's,
// and answers its index, -1 for a statement not recorded.
func (x *heldAttemptTracer) start(ctx context.Context, conn *pgx.Conn, sql string) int {
	x.mu.Lock()
	defer x.mu.Unlock()
	if !x.recording || conn.PgConn().PID() != x.pid || routeName(ctx) == "" {
		return -1
	}
	x.statements = append(x.statements, heldTracedStatement{sql: sql})
	return len(x.statements) - 1
}

func (x *heldAttemptTracer) end(ctx context.Context, tag pgconn.CommandTag) {
	index, ok := ctx.Value(tracedStatementKey{}).(int)
	if !ok || index < 0 {
		return
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if index < len(x.statements) {
		x.statements[index].tag = tag
	}
}

func (x *heldAttemptTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, tracedStatementKey{}, x.start(ctx, conn, data.SQL))
}

func (x *heldAttemptTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	x.end(ctx, data.CommandTag)
}

func (x *heldAttemptTracer) TraceBatchStart(ctx context.Context, conn *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	x.mu.Lock()
	defer x.mu.Unlock()
	recorded := x.recording && conn.PgConn().PID() == x.pid && routeName(ctx) != ""
	return context.WithValue(ctx, tracedBatchKey{}, recorded)
}

type tracedBatchKey struct{}

func (x *heldAttemptTracer) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	if recorded, _ := ctx.Value(tracedBatchKey{}).(bool); !recorded {
		return
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	x.statements = append(x.statements, heldTracedStatement{sql: data.SQL, tag: data.CommandTag})
}

func (x *heldAttemptTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// heldRowTry is an owner call's try of an owner's row beside an earlier build (store.tryOwnerRows),
// exclusive or shared.
var heldRowTry = regexp.MustCompile(`(?is)from (issues|projects|artifacts) where (key|id) = any\(\$1::(text|uuid)\[\]\) order by (key collate "C"|id) for (no key update|share) skip locked`)

// writingSQL is a statement whose SQL writes a row; bookkeepingSQL one whose writes are the keyed
// layer's own (request_keys, request_key_steps), which a replay inside that layer leaves alone.
var (
	writingSQL     = regexp.MustCompile(`(?is)\b(insert\s+into|update\s+\S+\s+set|delete\s+from|merge\s+into)\b`)
	bookkeepingSQL = regexp.MustCompile(`(?is)\b(insert\s+into|update|delete\s+from)\s+request_key(s|_steps)\b`)
)

// heldVerdict is what heldAttemptsOf found: how many held row tries the request made, the first
// write it committed ("" for none), and the tries it made after that commit.
type heldVerdict struct {
	tries  int
	commit string
	after  []string
}

// heldAttemptsOf reads statements, one backend's in the order they ran, for the request's held row
// tries and its first commit: the COMMIT of a transaction one of whose statements wrote a row other
// than the keyed layer's bookkeeping, or such a write run alone, outside any transaction.
func heldAttemptsOf(statements []heldTracedStatement) heldVerdict {
	var verdict heldVerdict
	inTransaction, wrote := false, ""
	for _, statement := range statements {
		sql := strings.ToLower(strings.TrimSpace(statement.sql))
		switch {
		case strings.HasPrefix(sql, "begin"):
			inTransaction, wrote = true, ""
		case strings.HasPrefix(sql, "commit"):
			if inTransaction && wrote != "" && verdict.commit == "" {
				verdict.commit = wrote
			}
			inTransaction, wrote = false, ""
		case strings.HasPrefix(sql, "rollback") && !strings.HasPrefix(sql, "rollback to"):
			inTransaction, wrote = false, ""
		}
		if heldRowTry.MatchString(statement.sql) {
			verdict.tries++
			if verdict.commit != "" {
				verdict.after = append(verdict.after, firstChars(statement.sql, 160))
			}
		}
		if !statementWrote(statement) {
			continue
		}
		if inTransaction {
			if wrote == "" {
				wrote = firstChars(statement.sql, 160)
			}
		} else if verdict.commit == "" {
			verdict.commit = firstChars(statement.sql, 160)
		}
	}
	return verdict
}

// statementWrote reports whether statement wrote a row other than the keyed layer's bookkeeping:
// an insert, update, delete or merge that touched one, or a select whose SQL writes (a writing
// CTE), which its tag cannot count.
func statementWrote(statement heldTracedStatement) bool {
	if !writingSQL.MatchString(statement.sql) || bookkeepingSQL.MatchString(statement.sql) {
		return false
	}
	tag := statement.tag
	switch {
	case tag.Insert(), tag.Update(), tag.Delete():
		return tag.RowsAffected() > 0
	case strings.HasPrefix(tag.String(), "MERGE"):
		return tag.RowsAffected() > 0
	}
	return tag.Select()
}
