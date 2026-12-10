package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A write of this build beside an earlier build (protocol 0). That build serialises an owner's
// writers on the owner's row, which its writer holds `for no key update` from its first statement,
// and takes no owner lock; while it is in the fleet, a held transaction of this build only tries
// the row at its owner call, and where the row is held the call answers a busy
// (store.HoldRowsBusy) and its transaction rolls back. Every row here registers such a process
// before the server it drives exists (earlierBuildStore), holds the owner's row on the test's own
// connection as that build's writer does past several session-level tries
// (storetest.HoldPastTries), and requires the write to wait for the row outside any transaction -
// every sample of its backend on the row wait's own statement, none of its transactions older than
// one try - and, once the row is let go, to write under the owner's lock in another
// virtualtransaction than the ones it waited in, and to answer as it does with no holder. A build
// that waits for the row inside the write's transaction keeps that transaction open for as long as
// the row is held, which is what each row's base control shows.

// earlierBuildStore is a database whose fleet holds a live process of an earlier build, registered
// as registerEarlierBuildProcess registers one, before any server of the test runs on it, so the
// registration's wait for the owner lock gate waits for no transaction of the test's.
func earlierBuildStore(t testing.TB) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into server_processes (instance, commit, signing_keys)
		values (gen_random_uuid(), 'earlier0build', '{fingerprint}')`); err != nil {
		t.Fatalf("register a process of an earlier build: %v", err)
	}
	return database
}

// earlierBuildRoute is the route fixture of a row beside an earlier build: its server runs on an
// earlierBuildStore, and its documents settle only when a row asks them to, so no settlement holds
// an owner row the row holds.
func earlierBuildRoute(t *testing.T) routeFixture {
	t.Helper()
	return routeFixture{options: testServerOptions{settle: time.Hour, store: earlierBuildStore(t)}}
}

// rowWaitStatements is the row lock a writer of each kind of owner takes beside an earlier build,
// `for no key update`: the statement a wait for that row runs, outside its transaction
// (store.WaitForOwnerRows), or, in a build that waits inside, in its owner call (lockOwnerRows).
var rowWaitStatements = map[store.OwnerKind]string{
	store.OwnerIssue:   `select key from issues where key = any($1::text[]) order by key collate "C" for no key update`,
	store.OwnerProject: `select key from projects where key = any($1::text[]) order by key collate "C" for no key update`,
}

// heldEarlierBuildRow is owner's row as an earlier build's writer holds it (storetest.HeldOwnerRow),
// waited for on the statement rowWaitStatements spells for its kind.
func heldEarlierBuildRow(t *testing.T, database *store.Store, owner store.Owner) storetest.HeldWaitLock {
	t.Helper()
	statement, ok := rowWaitStatements[owner.Kind]
	if !ok {
		t.Fatalf("no row wait statement for owner %s", owner.LockKey())
	}
	return storetest.HeldOwnerRow(t, database, owner, statement)
}

// requireHeldRowWaitedOutside holds write's owner's row as an earlier build's writer does past
// several tries, requires write's backend to have waited for it outside its transaction and written
// in another one once it was let go, and then write's own answer (lockedItemWrite.wrote).
func requireHeldRowWaitedOutside(t *testing.T, write lockedItemWrite) {
	t.Helper()
	lock := heldEarlierBuildRow(t, write.database, write.owner)
	_, samples := storetest.HoldPastTries(t, write.database, write.pid, lock, write.call)
	samples.RequireOutside(t, lock.Statement)
	write.wrote(t)
}

// A route beside an earlier build whose held attempt meets that build's writer holding the owner's
// row: the attempt rolls back, the route chain waits for the row holding nothing and runs the route
// again (replayHeldBusy), and the client is answered once, by the run that found the row free. The
// design gates write answers its owner lock's error itself (H, writeHandlerError in place); the
// handoff returns it to its route, which answers it (E), and is sent under an Idempotency-Key, so
// the keyed layer claims the key once and keeps the one answer the run that wrote gave: a repeat
// under the key is answered that answer and writes no second handoff.
func TestARouteBesideAnEarlierBuildRunsAgainOnceTheBusyRowIsFree(t *testing.T) {
	// Not parallel: every row checks HeldWaitTransactionBound over a hold longer than 5 s.
	t.Run("H/putIssueDesignGates", func(t *testing.T) {
		requireHeldRowWaitedOutside(t, readyDesignGates(t, earlierBuildRoute(t)))
	})
	t.Run("E/recordHandoff-keyed", func(t *testing.T) {
		fixture := earlierBuildRoute(t).issue(t, "A keyed handoff")
		handler, pid := oneConnectionHandler(t, fixture.deps)
		key := "held-handoff-" + uuid.NewString()
		// The request is built here, on the test's goroutine (recordRouteRequest); the hold serves
		// it on its other goroutine, where nothing can fail the test.
		request := recordRouteRequest(t, fixture.handler, func(handler http.Handler) *httptest.ResponseRecorder {
			return keyedHandoff(t, handler, fixture.issueKey, key)
		})
		send := func() *httptest.ResponseRecorder { return request.serve(handler) }
		lock := heldEarlierBuildRow(t, fixture.database, store.IssueOwner(fixture.issueKey))
		answer, samples := storetest.HoldPastTries(t, fixture.database, pid, lock, send)
		samples.RequireOutside(t, lock.Statement)
		if answer.Code != http.StatusCreated {
			t.Fatalf("the keyed handoff once the row was released: status=%d body=%s", answer.Code, answer.Body.String())
		}
		if stored := countRows(t, fixture.database, `select count(*) from request_keys where idempotency_key = $1 and status = 201`, key); stored != 1 {
			t.Fatalf("the key holds %d answers of 201, want the one the run that wrote gave", stored)
		}
		if keys := countRows(t, fixture.database, `select count(*) from request_keys where idempotency_key = $1`, key); keys != 1 {
			t.Fatalf("the key was claimed %d times, want once", keys)
		}
		repeat := keyedHandoff(t, handler, fixture.issueKey, key)
		if repeat.Code != http.StatusCreated || !bytes.Equal(repeat.Body.Bytes(), answer.Body.Bytes()) {
			t.Fatalf("the repeat under the key answered status=%d body=%s, want the stored 201 %s",
				repeat.Code, repeat.Body.String(), answer.Body.String())
		}
		if handoffs := countRows(t, fixture.database, `select count(*) from handoffs where issue_key = $1`, fixture.issueKey); handoffs != 1 {
			t.Fatalf("the issue holds %d handoffs, want the one the keyed write made", handoffs)
		}
	})
}

// keyedHandoff sends a session's handoff of the implement phase on issueKey under key.
func keyedHandoff(t *testing.T, handler http.Handler, issueKey, key string) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(map[string]any{"actor": sessionActor(), "body": `{"summary":"The migration section is in."}`})
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/issues/"+issueKey+"/handoffs/implement", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer agent-token")
	request.Header.Set(contracts.IdempotencyKeyHeader, key)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

// A request whose client goes away while it waits for an earlier build's writer to give back the
// owner's row it met busy ends there: the wait answers its context's end, and no backend of the
// request waits on anything, holds an advisory lock or keeps a transaction open, and it wrote
// nothing. Once the row is given back the same request, sent again, writes.
func TestARouteCancelledWhileItWaitsForABusyRowLeavesNothingBehind(t *testing.T) {
	// Not parallel: the hold waits for the request's one backend to queue.
	fixture := earlierBuildRoute(t).issue(t, "Gates whose writer leaves")
	handler, pid := oneConnectionHandler(t, fixture.deps)
	statement := rowWaitStatements[store.OwnerIssue]
	ctx := context.Background()
	holder, err := fixture.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, statement, []string{fixture.issueKey}); err != nil {
		t.Fatalf("hold the issue's row as an earlier build's writer does: %v", err)
	}
	gates := map[string]any{"gates": []issueDesignGate{{Step: "spec", ArtifactID: fixture.artifactID}}, "actor": sessionActor()}
	requestCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	answered := make(chan *httptest.ResponseRecorder, 1)
	request := designGatesRequest(t, requestCtx, fixture.issueKey, gates)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		answered <- response
	}()
	if waiting := storetest.WaitForStatementBehind(t, fixture.database, holder, statement); waiting != pid {
		t.Fatalf("backend %d waits for the row, want the request's own %d", waiting, pid)
	}
	cancel()
	answer := testwait.Receive(t, "the cancelled request's answer", answered)
	if answer.Code < http.StatusBadRequest {
		t.Fatalf("the cancelled request answered status=%d body=%s, want its context's end", answer.Code, answer.Body.String())
	}
	// Read through the pool, a fresh view of pg_stat_activity on each read: the holder's
	// transaction would freeze the view at its first read for the rest of the wait.
	testwait.Until(t, "nothing of the cancelled request to remain", func() (string, bool) {
		var waiting, advisory int
		var open bool
		if err := fixture.database.Pool.QueryRow(ctx, `
			select (select count(*) from pg_stat_activity where datname = current_database() and cardinality(pg_blocking_pids(pid)) > 0),
			       (select count(*) from pg_locks where pid = $1 and locktype = 'advisory'),
			       exists (select from pg_stat_activity where pid = $1 and xact_start is not null)`, pid).Scan(&waiting, &advisory, &open); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("waiting %d, advisory locks of the request's backend %d, transaction open %t", waiting, advisory, open),
			waiting == 0 && advisory == 0 && !open
	})
	if written := fixture.rowCount(t, `select count(*) from design_gates where issue = $1`, fixture.issueKey); written != 0 {
		t.Fatalf("the cancelled request wrote %d design gates, want none", written)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if again := designGatesUnder(t, ctx, handler, fixture.issueKey, gates); again.Code != http.StatusOK {
		t.Fatalf("the same request once the row was given back: status=%d body=%s", again.Code, again.Body.String())
	}
	if written := fixture.rowCount(t, `select count(*) from design_gates where issue = $1`, fixture.issueKey); written != 1 {
		t.Fatalf("the issue holds %d design gates once the request ran again, want one", written)
	}
}

// designGatesUnder publishes body as issueKey's design gates, a session's request, under ctx.
func designGatesUnder(t *testing.T, ctx context.Context, handler http.Handler, issueKey string, body any) *httptest.ResponseRecorder {
	t.Helper()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, designGatesRequest(t, ctx, issueKey, body))
	return response
}

// designGatesRequest is the request designGatesUnder serves, with the agent's token. It fails t for
// a body it cannot encode, so a test that serves it on a goroutine of its own builds it on the
// test's goroutine.
func designGatesRequest(t *testing.T, ctx context.Context, issueKey string, body any) *http.Request {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the request's body: %v", err)
	}
	request := httptest.NewRequestWithContext(ctx, http.MethodPut, "/api/v1/issues/"+issueKey+"/design-gates", bytes.NewReader(data))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer agent-token")
	return request
}

// The attempts that retry themselves beside an earlier build (store.RetryHeld), because a busy
// there comes after a commit or a call to another service of the same request, or in no request at
// all: each one, its owner's row held past several tries, waits for the row outside its
// transaction, writes under the owner's lock in another transaction once the row is let go, and
// answers as it does with no holder. Each runs under a context the pool tracks, as its production
// entry point's does.
func TestEverySeamBesideAnEarlierBuildWaitsForTheBusyRowOutsideItsTransaction(t *testing.T) {
	// Not parallel: every row checks HeldWaitTransactionBound over a hold longer than 5 s.
	t.Run("A/settleDeliveryAttempt", testEarlierBuildDeliverySettle)
	t.Run("B/recordPendingMessageDelivery", func(t *testing.T) {
		requireHeldRowWaitedOutside(t, readyMessageRetry(t, earlierBuildRoute(t)))
	})
	t.Run("C/claimCommentDeliveryAttempt", func(t *testing.T) {
		requireHeldRowWaitedOutside(t, readyMentionRetry(t, earlierBuildRoute(t)))
	})
	t.Run("D/recordWithdrawals", testEarlierBuildWithdrawals)
	t.Run("E/completeSubscriptionRemoval", testEarlierBuildSubscriptionCompletion)
	t.Run("F/planStatusChangeUnderLocks", testEarlierBuildStatusChangePlan)
	t.Run("F/statusChangeRun.finish", func(t *testing.T) { testEarlierBuildStatusChangeFinish(t, false) })
	t.Run("G/createStoredMessage", testEarlierBuildMessageCreate)
	t.Run("results/recordResultWithFreshWords", func(t *testing.T) {
		requireHeldRowWaitedOutside(t, readyResultHeldOnTheRecordingIssue(t, earlierBuildRoute(t)))
	})
	t.Run("sweep/settleUndeliverableMention", testEarlierBuildUndeliverableMention)
	t.Run("ask-repair/repairIssueAsksOf", testEarlierBuildIssueAskRepair)
	t.Run("ask-rewrite/applyAskRewrite", func(t *testing.T) { testEarlierBuildRewriteWrite(t, false) })
	t.Run("ask-rewrite/writeAskRewriteFailure", func(t *testing.T) { testEarlierBuildRewriteWrite(t, true) })
	t.Run("parent-status-fix/fixParentStatuses", testEarlierBuildParentStatusFix)
}

// A write that runs on a context outliving its client (outlivingTheClient) and meets a busy row
// goes on waiting for it after its client went away, and writes once the row is given back: the
// settle of a message's send, a person's Retry of a message's delivery, and a status change's
// finish. The client's context is cancelled once the write waits for the row outside its
// transaction.
func TestASeamOnAContextThatOutlivesItsClientFinishesAfterTheClientLeaves(t *testing.T) {
	// Not parallel: each row waits for the request's one backend to queue.
	t.Run("A/settleDeliveryAttempt", testEarlierBuildDeliverySettleOutlivingItsClient)
	t.Run("B/recordPendingMessageDelivery", testEarlierBuildMessageRetryOutlivingItsClient)
	t.Run("F/statusChangeRun.finish", func(t *testing.T) { testEarlierBuildStatusChangeFinish(t, true) })
}

// heldSettleListener is a listener for session s1 whose send of a message waits, once it has
// arrived, until release is called: the request then holds no connection and its next statement
// is the settle's.
func heldSettleListener(t *testing.T) (url string, entered <-chan struct{}, release func()) {
	t.Helper()
	arrived, released := make(chan struct{}, 1), make(chan struct{})
	sessions := `[{"session_id":"s1","title":"planner","capabilities":["btw"]}]`
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			writeSessionRecord(t, w, sessions, "s1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			arrived <- struct{}{}
			<-released
			_, _ = w.Write([]byte(`{"event_id":"held-settle-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	testcleanup.Add(t, listener.Close)
	var once sync.Once
	release = func() { once.Do(func() { close(released) }) }
	testcleanup.Add(t, release)
	return listener.URL, arrived, release
}

// testEarlierBuildDeliverySettle sends a message to s1, holds the issue's row once the send has
// reached the listener, and lets the send answer: the settle meets the row busy, waits for it
// outside its transaction and records the attempt sent once it is given back.
func testEarlierBuildDeliverySettle(t *testing.T) {
	url, entered, release := heldSettleListener(t)
	fixture := routeFixture{options: testServerOptions{envoyURL: url, settle: time.Hour, store: earlierBuildStore(t)}}.issue(t, "A settle behind an earlier build")
	callHandler, pid := oneConnectionHandler(t, fixture.deps)
	answered := startJSONRequest(t, t.Context(), callHandler, http.MethodPost, "/api/v1/issues/"+fixture.issueKey+"/messages", map[string]any{
		"body": "Did this ship?", "target": "session:s1", "delivery": "btw",
	})
	testwait.Receive(t, "the message to reach its listener before settling", entered)
	lock := heldEarlierBuildRow(t, fixture.database, store.IssueOwner(fixture.issueKey))
	answer, samples := storetest.HoldPastTries(t, fixture.database, pid, lock, func() *httptest.ResponseRecorder {
		release()
		return <-answered
	})
	samples.RequireOutside(t, lock.Statement)
	requireSentMessage(t, fixture.database, answer)
}

// requireSentMessage requires answer to be a created message of one attempt, sent, as stored.
func requireSentMessage(t *testing.T, database *store.Store, answer *httptest.ResponseRecorder) {
	t.Helper()
	if answer.Code != http.StatusCreated {
		t.Fatalf("send once the row was released: %d %s", answer.Code, answer.Body.String())
	}
	message := decodeBody[model.Message](t, answer)
	if len(message.Deliveries) != 1 || message.Deliveries[0].State != "sent" {
		t.Fatalf("settled message deliveries = %+v, want one sent", message.Deliveries)
	}
	if rows := countRows(t, database, `select count(*) from message_deliveries where message_id = $1 and state = 'sent'`, message.ID); rows != 1 {
		t.Fatalf("stored sent attempts = %d, want one", rows)
	}
}

// testEarlierBuildDeliverySettleOutlivingItsClient is testEarlierBuildDeliverySettle whose client
// goes away while the settle waits for the row: the settle, on the send's context
// (context.WithoutCancel), records the attempt sent once the row is given back all the same.
func testEarlierBuildDeliverySettleOutlivingItsClient(t *testing.T) {
	url, entered, release := heldSettleListener(t)
	fixture := routeFixture{options: testServerOptions{envoyURL: url, settle: time.Hour, store: earlierBuildStore(t)}}.issue(t, "A settle whose client leaves")
	callHandler, pid := oneConnectionHandler(t, fixture.deps)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	answered := startJSONRequest(t, ctx, callHandler, http.MethodPost, "/api/v1/issues/"+fixture.issueKey+"/messages", map[string]any{
		"body": "Did this ship?", "target": "session:s1", "delivery": "btw",
	})
	testwait.Receive(t, "the message to reach its listener before settling", entered)
	settled := leaveWhileTheRowIsHeld(t, fixture.database, store.IssueOwner(fixture.issueKey), pid, cancel, release, answered)
	message := decodeBody[model.Message](t, settled)
	if rows := countRows(t, fixture.database, `select count(*) from message_deliveries where message_id = $1 and state = 'sent'`, message.ID); rows != 1 {
		t.Fatalf("stored sent attempts once the row was given back after the client left = %d, want one", rows)
	}
}

// leaveWhileTheRowIsHeld holds owner's row as an earlier build's writer does, runs let (which lets
// the request on to the write that meets it; nil for none), waits for the request's backend pid to
// wait for the row outside its transaction, cancels the client's context with leave, requires that
// backend to be still waiting for the row, gives the row back, and answers the request's answer.
func leaveWhileTheRowIsHeld(
	t *testing.T, database *store.Store, owner store.Owner, pid uint32, leave, let func(), answered <-chan *httptest.ResponseRecorder,
) *httptest.ResponseRecorder {
	t.Helper()
	ctx := context.Background()
	statement := rowWaitStatements[owner.Kind]
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, statement, []string{owner.Key}); err != nil {
		t.Fatalf("hold the row of %s as an earlier build's writer does: %v", owner.LockKey(), err)
	}
	if let != nil {
		let()
	}
	if waiting := storetest.WaitForStatementBehind(t, database, holder, statement); waiting != pid {
		t.Fatalf("backend %d waits for the row, want the request's own %d", waiting, pid)
	}
	leave()
	// The wait's next try begins on the write's own context, which the client's end does not
	// reach: the backend queues behind the row again.
	testwait.Until(t, "the write to wait for the row again after its client left", func() (bool, bool) {
		select {
		case answer := <-answered:
			t.Fatalf("the write answered status=%d body=%s once its client left, while the row was still held", answer.Code, answer.Body.String())
		default:
		}
		queued, err := storetest.QueuedBehind(ctx, holder, pid)
		if err != nil {
			t.Fatal(err)
		}
		return queued, queued
	})
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	return testwait.Receive(t, "the write's answer once the row was given back", answered)
}

// testEarlierBuildMessageRetryOutlivingItsClient is a person's Retry of a message's delivery whose
// client goes away while its claim waits for the issue's row: the claim, on the Retry's context
// that outlives its client, opens its attempt and sends it once the row is given back.
func testEarlierBuildMessageRetryOutlivingItsClient(t *testing.T) {
	base := earlierBuildRoute(t)
	base.options.envoyURL = itemRowSessionListener(t, "btw").URL
	fixture := base.issue(t, "A retry whose client leaves")
	message := createIssueMessage(t, fixture.handler, fixture.issueKey, map[string]any{
		"body": "Did this ship?", "target": "session:s1", "delivery": "btw",
	}, "alice")
	callHandler, pid := oneConnectionHandler(t, fixture.deps)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	answered := make(chan *httptest.ResponseRecorder, 1)
	// The retry's request is built here, on the test's goroutine, where building one can fail the
	// test; the retry serves it on a goroutine of its own once the row is held.
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/messages/"+message.ID+"/deliveries",
		map[string]any{"delivery": "btw"}, "alice").WithContext(ctx)
	retry := func() {
		go func() {
			response := httptest.NewRecorder()
			callHandler.ServeHTTP(response, request)
			answered <- response
		}()
	}
	leaveWhileTheRowIsHeld(t, fixture.database, store.IssueOwner(fixture.issueKey), pid, cancel, retry, answered)
	if attempts := countRows(t, fixture.database, `select count(*) from message_deliveries where message_id = $1 and attempt = 2 and state = 'sent'`, message.ID); attempts != 1 {
		t.Fatalf("the retry's attempt once the row was given back after its client left: %d sent, want one", attempts)
	}
}

// testEarlierBuildWithdrawals records a stopped session's withdrawal of a message it was sent,
// behind the message's issue's row.
func testEarlierBuildWithdrawals(t *testing.T) {
	handler, database, deps := newTestServer(t, testServerOptions{envoyURL: itemRowSessionListener(t, "btw").URL, settle: time.Hour, store: earlierBuildStore(t)})
	issue := createInteractionIssue(t, handler, "LOCK", "Withdraw behind an earlier build", "A spec.\n")
	message := createIssueMessage(t, handler, issue.Key, map[string]any{"body": "Queued work", "target": "session:s1", "delivery": "btw"}, "alice")
	ctx := store.WithTransactionTracking(context.Background())
	press := &pressTime{done: make(chan struct{})}
	if err := database.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&press.at); err != nil {
		t.Fatal(err)
	}
	close(press.done)
	call, pid := oneConnectionServer(t, deps)
	type answer struct {
		ids    []string
		counts withdrawalCounts
		err    error
	}
	lock := heldEarlierBuildRow(t, database, store.IssueOwner(issue.Key))
	got, samples := storetest.HoldPastTries(t, database, pid, lock, func() answer {
		ids, counts, err := call.recordWithdrawals(ctx, model.Actor{Kind: "user", ID: "alice"}, "s1", "held-turn", []string{message.ID}, press)
		return answer{ids, counts, err}
	})
	samples.RequireOutside(t, lock.Statement)
	if got.err != nil || len(got.ids) != 1 || got.ids[0] != message.ID || got.counts.recorded != 1 {
		t.Fatalf("withdrawal = %+v", got)
	}
	if rows := countRows(t, database, `select count(*) from message_deliveries where message_id = $1 and withdrawn_at is not null`, message.ID); rows != 1 {
		t.Fatalf("withdrawn attempts = %d, want one", rows)
	}
}

// testEarlierBuildSubscriptionCompletion completes a pending removal of a session's subscription
// behind the issue's row.
func testEarlierBuildSubscriptionCompletion(t *testing.T) {
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{settle: time.Hour, store: earlierBuildStore(t)})
	issue := createInteractionIssue(t, handler, "LOCK", "Complete a removal behind an earlier build", "A spec.\n")
	ctx := store.WithTransactionTracking(context.Background())
	own, actor := issueOwner(issue.Key), model.Actor{Kind: "user", ID: "alice"}
	seed, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer seed.Rollback(ctx)
	request, err := served.appendEvent(ctx, seed, own.event("subscription.remove_requested", actor, subscriptionRemovedPayload{
		SessionID: "s1", By: actor, Topics: []string{"notifications.dispatch.issue." + issue.Key}, Pending: true,
	}))
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	call, pid := oneConnectionServer(t, deps)
	type answer struct {
		event *model.Event
		err   error
	}
	lock := heldEarlierBuildRow(t, database, store.IssueOwner(issue.Key))
	got, samples := storetest.HoldPastTries(t, database, pid, lock, func() answer {
		event, err := call.completeSubscriptionRemoval(ctx, own, "s1", request.ID, actor)
		return answer{event, err}
	})
	samples.RequireOutside(t, lock.Statement)
	if got.err != nil || got.event == nil || got.event.Type != "subscription.removed" {
		t.Fatalf("completion = %+v, %v", got.event, got.err)
	}
	if rows := countRows(t, database, `select count(*) from events where issue_key = $1 and type = 'subscription.removed'`, issue.Key); rows != 1 {
		t.Fatalf("stored removals = %d, want one", rows)
	}
}

// testEarlierBuildStatusChangePlan sends a status change whose plan's owner call meets the issue's
// row held: the plan waits for it outside its transaction and the change applies once it is given
// back.
func testEarlierBuildStatusChangePlan(t *testing.T) {
	fixture := earlierBuildRoute(t).issue(t, "A status change behind an earlier build")
	write := fixture.routeWrite(t, "the issue's status", func(handler http.Handler) *httptest.ResponseRecorder {
		return dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+fixture.issueKey+"/status-change",
			map[string]any{"status": "in_progress"}, "alice")
	}, func(t *testing.T, answer *httptest.ResponseRecorder) {
		if answer.Code != http.StatusOK {
			t.Fatalf("the status change once the row was released: status=%d body=%s", answer.Code, answer.Body.String())
		}
		if moved := fixture.rowCount(t, `select count(*) from issues where key = $1 and status = 'in_progress'`, fixture.issueKey); moved != 1 {
			t.Fatal("the issue is not in progress after the status change answered 200")
		}
	})
	requireHeldRowWaitedOutside(t, write)
}

// testEarlierBuildStatusChangeFinish sends a status change of a root whose child include_children
// moves too, so its finish leaves a comment on the root under the root's owner lock; the test holds
// the root's row once the last step has committed, before the finish begins. The finish waits for
// the row outside its transaction and writes the comment once it is given back. leave makes the
// client go away while the finish waits, which the finish, on the call's context that outlives its
// client (statusChangeRun.outliving), outlasts.
func testEarlierBuildStatusChangeFinish(t *testing.T, leave bool) {
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour, store: earlierBuildStore(t)})
	root := createInteractionIssue(t, handler, "LOCK", "A root whose finish waits", "A spec.\n")
	child := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "LOCK", "title": "A child it moves", "parent": root.Key, "force": true,
	}, "alice")
	if child.Code != http.StatusCreated {
		t.Fatalf("create the child: status=%d body=%s", child.Code, child.Body.String())
	}
	// Both not started, so include_children moves the child to backlog in a step of its own and
	// the call's finish owes the root a comment listing that move (statusChangeRun.namedComment).
	childKey := decodeBody[model.Issue](t, child).Key
	if _, err := database.Pool.Exec(context.Background(), `update issues set status = 'todo' where key = any($1::text[])`, []string{root.Key, childKey}); err != nil {
		t.Fatalf("set the root and its child to todo: %v", err)
	}
	callStore, pid := oneConnectionStore(t, deps)
	callDeps := deps
	callDeps.Store = callStore
	mux := http.NewServeMux()
	served := register(mux, t.Context(), callDeps)
	testcleanup.Add(t, served.waitBackground)
	entered, release := make(chan struct{}, 1), make(chan struct{})
	var released sync.Once
	let := func() { released.Do(func() { close(release) }) }
	defer let()
	steps := 0
	served.statusChangeAfterStep = func(context.Context, int) {
		if steps++; steps == 2 {
			entered <- struct{}{}
			<-release
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	answered := startJSONRequest(t, ctx, mux, http.MethodPost, "/api/v1/issues/"+root.Key+"/status-change",
		map[string]any{"status": "backlog", "include_children": true})
	select {
	case <-entered:
	case early := <-answered:
		t.Fatalf("the status change answered status=%d body=%s before its second step committed; want two steps, the child's and the root's",
			early.Code, early.Body.String())
	}
	var answer *httptest.ResponseRecorder
	if leave {
		answer = leaveWhileTheRowIsHeld(t, database, store.IssueOwner(root.Key), pid, cancel, let, answered)
	} else {
		lock := heldEarlierBuildRow(t, database, store.IssueOwner(root.Key))
		var samples storetest.HeldWaitSamples
		answer, samples = storetest.HoldPastTries(t, database, pid, lock, func() *httptest.ResponseRecorder {
			let()
			return <-answered
		})
		samples.RequireOutside(t, lock.Statement)
		if answer.Code != http.StatusOK {
			t.Fatalf("the status change once the row was released: status=%d body=%s", answer.Code, answer.Body.String())
		}
	}
	if comments := countRows(t, database, `select count(*) from comments where issue_key = $1 and body like 'Dispatch changed the issues below%'`, root.Key); comments != 1 {
		t.Fatalf("the root holds %d comments of the status change's finish, want one", comments)
	}
}

// testEarlierBuildMessageCreate sends a message on an issue whose row is held: the message's own
// transaction waits for the row outside itself (createStoredMessage), and the message is stored and
// sent once the row is given back.
func testEarlierBuildMessageCreate(t *testing.T) {
	base := earlierBuildRoute(t)
	base.options.envoyURL = itemRowSessionListener(t, "btw").URL
	fixture := base.issue(t, "A message behind an earlier build")
	write := fixture.routeWrite(t, "the message", func(handler http.Handler) *httptest.ResponseRecorder {
		return dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+fixture.issueKey+"/messages", map[string]any{
			"body": "Did this ship?", "target": "session:s1", "delivery": "btw",
		}, "alice")
	}, func(t *testing.T, answer *httptest.ResponseRecorder) {
		requireSentMessage(t, fixture.database, answer)
		if stored := fixture.rowCount(t, `select count(*) from messages where issue_key = $1`, fixture.issueKey); stored != 1 {
			t.Fatalf("the issue holds %d messages, want the one the write stored", stored)
		}
	})
	requireHeldRowWaitedOutside(t, write)
}

// testEarlierBuildUndeliverableMention settles an owed mention attempt nothing can send, the
// delivery sweep's settle, behind the issue's row.
func testEarlierBuildUndeliverableMention(t *testing.T) {
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{settle: time.Hour, store: earlierBuildStore(t)})
	rig := sweepRig{t: t, database: database}
	issue := createTestIssue(t, handler, "LOCK", "A gone mention behind an earlier build")
	gone := rig.strandMentions(issue, 1, "10 minutes", false)
	ctx := store.WithTransactionTracking(context.Background())
	owed, _, err := served.undeliverableDeliveries(ctx)
	if err != nil || len(owed) != 1 {
		t.Fatalf("undeliverable attempts = %+v, %v", owed, err)
	}
	call, pid := oneConnectionServer(t, deps)
	type answer struct {
		settled bool
		err     error
	}
	lock := heldEarlierBuildRow(t, database, store.IssueOwner(issue))
	got, samples := storetest.HoldPastTries(t, database, pid, lock, func() answer {
		settled, err := call.settleUndeliverableMention(ctx, owed[0])
		return answer{settled, err}
	})
	samples.RequireOutside(t, lock.Statement)
	if got.err != nil || !got.settled {
		t.Fatalf("settle = %t, %v", got.settled, got.err)
	}
	if failed := rig.count(`select count(*) from comment_deliveries where comment_id = any($1::uuid[]) and state = 'failed'`, gone); failed != 1 {
		t.Fatalf("failed attempts = %d, want one", failed)
	}
}

// testEarlierBuildIssueAskRepair repairs the asks of a closed issue whose close withdrew none of
// them, behind the issue's row: the repair's reservations and preparation are given back before it
// waits, and it withdraws the ask once the row is given back.
func testEarlierBuildIssueAskRepair(t *testing.T) {
	fixture := newRepairFixture(t)
	issue := createInteractionIssue(t, fixture.handler, "LOCK", "An older close behind an earlier build", "Context.\n")
	id := createSessionAsk(t, fixture.handler, issue.Key, "Which region?")
	actor := model.Actor{Kind: "user", ID: "alice"}
	// The create armed the spec's settlement, and the close stops a settle timer it finds armed
	// (docs closeRecordLocked), leaving the row to the resumption, which this fixture never runs.
	// So the spec settles on the open issue first (awaitIssueRoomsClosed), and awaitTheGateFree
	// below finds no settlement owed.
	awaitSettled(t, fixture.database, issue.PrimaryArtifactID)
	closeWithoutWithdrawing(t, fixture, issue.Key, &actor, time.Now().Add(-time.Hour))
	awaitTheGateFree(t, fixture.database, issue.PrimaryArtifactID)
	registerEarlierBuildProcess(t, fixture.database)
	// The repair's attempt runs under docs.Service.WithPrepared, which waits for the busy row on
	// its document service's pool (store.RetryHeld there), so the server and its document service
	// share the one connection the hold watches.
	call, pid := oneConnectionServerAndDocs(t, fixture.deps)
	type answer struct {
		repaired IssueAskRepair
		err      error
	}
	lock := heldEarlierBuildRow(t, fixture.database, store.IssueOwner(issue.Key))
	got, samples := storetest.HoldPastTries(t, fixture.database, pid, lock, func() answer {
		repaired, err := call.repairIssueAsksOf(store.WithTransactionTracking(context.Background()), issue.Key)
		return answer{repaired, err}
	})
	samples.RequireOutside(t, lock.Statement)
	if got.err != nil || got.repaired.Withdrawn != 1 {
		t.Fatalf("repair = %+v, %v", got.repaired, got.err)
	}
	requireWithdrawn(t, fixture.handler, issue.Key, id, actor)
}

// oneConnectionServerAndDocs is oneConnectionServer whose document service shares its one
// connection (oneConnectionProcess), for a seam whose attempt runs under
// docs.Service.WithPrepared: that waits for a busy legacy row on its document service's pool, and
// so on the backend the test watches, as it does where one process serves both on one pool.
func oneConnectionServerAndDocs(t *testing.T, deps Deps) (*server, uint32) {
	t.Helper()
	callDeps, pid := oneConnectionProcess(t, deps)
	served := register(http.NewServeMux(), t.Context(), callDeps)
	testcleanup.Add(t, served.waitBackground)
	return served, pid
}

// testEarlierBuildRewriteWrite writes a person's Rewrite of an ask (applyAskRewrite), or its
// failure (writeAskRewriteFailure), behind the issue's row, on the run's tracked context.
func testEarlierBuildRewriteWrite(t *testing.T, failed bool) {
	fixture := newItemRowFixture(t, testServerOptions{settle: time.Hour, store: earlierBuildStore(t)}, "A rewrite behind an earlier build", "A spec.\n")
	id := createSessionAsk(t, fixture.handler, fixture.issueKey, "Which region?")
	// applyAskRewrite's attempt runs under docs.Service.WithPrepared, as the repair's does.
	call, pid := oneConnectionServerAndDocs(t, fixture.deps)
	ctx := store.WithTransactionTracking(context.Background())
	ask, err := call.loadAsk(ctx, fixture.database.Pool, id)
	if err != nil {
		t.Fatal(err)
	}
	original, err := encodeJSON(askWordingRead(ask))
	if err != nil {
		t.Fatal(err)
	}
	run := askRewriteRun{askID: id, run: uuid.NewString(), person: model.Actor{Kind: "user", ID: "alice"}}
	if _, err := fixture.database.Pool.Exec(ctx, `insert into ask_rewrites (ask_id, run, state, asked_by, original) values ($1, $2, 'rewriting', '{"kind":"user","id":"alice"}', $3)`, id, run.run, original); err != nil {
		t.Fatal(err)
	}
	lock := heldEarlierBuildRow(t, fixture.database, store.IssueOwner(fixture.issueKey))
	got, samples := storetest.HoldPastTries(t, fixture.database, pid, lock, func() error {
		if failed {
			return call.writeAskRewriteFailure(ctx, run, "The model refused the rewrite.")
		}
		read := reviewer.Text{Body: ask.Question, Options: ask.Options, Multiple: ask.Multiple}
		rewrite := read
		rewrite.Body = "Which deployment region should we use?"
		reason, err := call.applyAskRewrite(ctx, run, read, rewrite, model.AskRewriteEdit{By: model.RewriteByPerson, AskedBy: run.person})
		if err == nil && reason != "" {
			err = fmt.Errorf("rewrite refused: %s", reason)
		}
		return err
	})
	samples.RequireOutside(t, lock.Statement)
	if got != nil {
		t.Fatal(got)
	}
	want := "rewritten"
	if failed {
		want = "failed"
	} else if question := fixture.askQuestion(t, id); question != "Which deployment region should we use?" {
		t.Fatalf("rewritten question = %q", question)
	}
	var state string
	if err := fixture.database.Pool.QueryRow(ctx, `select state from ask_rewrites where ask_id = $1`, id).Scan(&state); err != nil || state != want {
		t.Fatalf("rewrite state = %q, %v, want %q", state, err, want)
	}
}

// testEarlierBuildParentStatusFix runs R25's fix (fixParentStatuses) over an open child under a
// done parent, behind the child's row: the fix's plan, which reads the issues under their owners and
// writes nothing, waits for the row outside its transaction, and once the row is let go the fix's
// step unlinks the child under the child's owner lock in another transaction than the ones the plan
// waited in. The proof is that step's write: the read witness of the plan
// (api.planParentStatusFixUnderLocks) holds back reads of issues with a lock the earlier build's
// holder of an issue's row excludes.
func testEarlierBuildParentStatusFix(t *testing.T) {
	fixture := newItemRowFixture(t, testServerOptions{settle: time.Hour, store: earlierBuildStore(t)}, "A done parent behind an earlier build", "A spec.\n")
	created := dispatchRequest(t, fixture.handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "LOCK", "title": "Open child", "parent": fixture.issueKey, "force": true}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create child: %d %s", created.Code, created.Body.String())
	}
	child := decodeBody[model.Issue](t, created)
	ctx := context.Background()
	if _, err := fixture.database.Pool.Exec(ctx, `update issues set status = 'done', closed_at = now() where key = $1`, fixture.issueKey); err != nil {
		t.Fatal(err)
	}
	call, pid := oneConnectionServer(t, fixture.deps)
	lock := heldEarlierBuildRow(t, fixture.database, store.IssueOwner(child.Key))
	got, samples := storetest.HoldPastTries(t, fixture.database, pid, lock, func() error {
		return call.fixParentStatuses(ctx)
	})
	samples.RequireOutside(t, lock.Statement)
	if got != nil {
		t.Fatalf("the parent status fix once the row was released: %v", got)
	}
	var parent *string
	if err := fixture.database.Pool.QueryRow(ctx, `select parent_key from issues where key = $1`, child.Key).Scan(&parent); err != nil || parent != nil {
		t.Fatalf("child's parent after the fix = %v, %v, want none", parent, err)
	}
}
