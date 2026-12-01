package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// assertRetryable fails the test unless response has status and code, Retry-After: 1 and
// Cache-Control: no-store, in Dispatch's {error, code} body.
func assertRetryable(t *testing.T, response *http.Response, status int, code string) {
	t.Helper()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the answer: %v", err)
	}
	var body struct{ Error, Code string }
	if response.StatusCode != status || json.Unmarshal(data, &body) != nil || body.Code != code || body.Error == "" {
		t.Fatalf("status=%d body=%s, want %d %s with a message", response.StatusCode, data, status, code)
	}
	if got := response.Header.Get("Retry-After"); got != "1" {
		t.Fatalf("Retry-After = %q, want 1", got)
	}
	if got := response.Header.Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
}

// assertDatabaseBusy is assertRetryable for the 503 DATABASE_BUSY /api/v1 answers a call the
// database did not serve with.
func assertDatabaseBusy(t *testing.T, response *http.Response) {
	t.Helper()
	assertRetryable(t, response, apicode.DatabaseBusy.V1Status(), apicode.DatabaseBusy.V1Name())
}

// assertOutcomeUnknown fails the test unless response is 500 COMMIT_OUTCOME_UNKNOWN with no
// Retry-After: the call may have committed, so the client is not told to send it again.
func assertOutcomeUnknown(t *testing.T, response *http.Response) {
	t.Helper()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the answer: %v", err)
	}
	code := apicode.CommitOutcomeUnknown
	if response.StatusCode != code.V1Status() || !strings.Contains(string(data), `"code":"`+code.V1Name()+`"`) {
		t.Fatalf("status=%d body=%s, want %s", response.StatusCode, data, code)
	}
	if retry := response.Header.Get("Retry-After"); retry != "" {
		t.Fatalf("Retry-After = %q, want none: the call may have committed", retry)
	}
}

// A request that cannot get a database connection within the request pool's acquire bound is
// answered 503 DATABASE_BUSY, which its client may retry, rather than 500. No pool has an acquire
// bound in production yet, so the test puts one on the request pool (store.BoundAcquires).
func TestARequestOnAFullPoolAnswersDatabaseBusy(t *testing.T) {
	t.Parallel()
	const bound = 300 * time.Millisecond
	handler, database, _ := newTestServer(t, testServerOptions{requestPoolSize: 1, acquireBound: bound})
	held, err := database.Pool.Acquire(context.Background())
	if err != nil {
		t.Fatalf("hold the request pool's one connection: %v", err)
	}
	defer held.Release()

	started := time.Now()
	response := sessionRequest(t, handler, http.MethodGet, "/api/v1/projects", nil)
	if answered := time.Since(started); answered > bound+200*time.Millisecond {
		t.Fatalf("answered after %v, want within the acquire bound %v + 200ms", answered, bound)
	}
	assertDatabaseBusy(t, response.Result())
}

// A /api/v2 read that cannot get a database connection is answered as its /api/v1 twin is: 503
// DATABASE_BUSY with Retry-After: 1 and Cache-Control: no-store, under the one name and status
// both versions give the code. writeHandlerError asks admission.WriteUnserved before it maps the
// error in the request's version, so the version never turns it into a 500. No pool has an acquire
// bound in production yet, so the test puts one on the request pool (store.BoundAcquires).
func TestAV2ReadOnAFullPoolAnswersDatabaseBusy(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{requestPoolSize: 1, acquireBound: partitionAcquireBound})
	held, err := database.Pool.Acquire(context.Background())
	if err != nil {
		t.Fatalf("hold the request pool's one connection: %v", err)
	}
	defer held.Release()

	response := sessionRequest(t, handler, http.MethodGet, "/api/v2/projects", nil)
	assertRetryable(t, response.Result(), apicode.DatabaseBusy.Status(), apicode.DatabaseBusy.Name())
}

// A read whose database stops answering - the socket times out while the read's own context is
// still live - is answered 503 DATABASE_BUSY with Retry-After, which its client may send again,
// and the line it is logged on names what the server read it as, a call the database never
// answered, and no value of the handler's error, whose text a caller's credential may have chosen
// (admission's unserved). Before this it fell through every classification to 500 INTERNAL with an
// `API handler failed` ERROR line, which told the client nothing to do and the operator nothing but
// that a handler had failed: three requests of INFRA-592's ten-times load step were answered that
// way, two of them on a statement-cache deallocation pgx runs before a read's first statement.
func TestAReadWhoseDatabaseStopsAnsweringIsRefusedDatabaseBusy(t *testing.T) {
	// Not parallel: it swaps the default logger (captureDebugLog, logtest.SetDefault).
	socket := storetest.NewStalledSocket(store.RequestsPool)
	logs := captureDebugLog(t)
	// The settlement of the seeded spec reads the same issue on a pool of its own; held off, it
	// cannot be the statement that arms the socket.
	handler, _, _ := newTestServer(t, testServerOptions{dialRequestPool: socket.Dial, settle: time.Hour})
	issue := createInteractionIssue(t, handler, "TEST", "The database stops answering", "A spec")

	socket.StallAfter(issue.Key)
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key, nil, "alice")

	if !socket.Fired() {
		t.Fatal("the socket never timed out, so the read was served as any other")
	}
	assertDatabaseBusy(t, response.Result())
	if failed := logs.Lines("API handler failed"); failed != "" {
		t.Fatalf("the read was logged as a fault of the server's:\n%s", failed)
	}
	busy := logs.Lines("request found the database busy")
	if !strings.Contains(busy, `reason="call unanswered"`) || strings.Contains(busy, "stopped answering") {
		t.Fatalf("logged %q, want a line naming the unanswered call the server read and none of the handler's error", busy)
	}
}

// A write whose database stops answering inside a statement of its transaction is refused the
// same way, and this is the surface the pool's own error mapping does not reach: a write runs
// its statements on the transaction it opened, which is pgx's and not store.Pool's, so nothing
// names the error before it reaches the handler. admission.WriteUnserved reads the socket's
// timeout off the error itself there (store.DatabaseStalled). The transaction rolled back, so
// the comment was not written and the client may send it again; a call whose outcome nobody
// knows - the commit, and a statement run outside any transaction - is 500
// COMMIT_OUTCOME_UNKNOWN instead, before this branch is reached.
func TestAWriteWhoseDatabaseStopsAnsweringIsRefusedDatabaseBusy(t *testing.T) {
	// Not parallel: it swaps the default logger (captureDebugLog, logtest.SetDefault).
	socket := storetest.NewStalledSocket(store.RequestsPool)
	logs := captureDebugLog(t)
	handler, _, _ := newTestServer(t, testServerOptions{dialRequestPool: socket.Dial, settle: time.Hour})
	issue := createInteractionIssue(t, handler, "TEST", "The database stops answering a write", "A spec")

	socket.StallAfter(issue.Key)
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
		map[string]any{"body": "A comment the database never answered"}, "alice")

	if !socket.Fired() {
		t.Fatal("the socket never timed out, so the write was served as any other")
	}
	assertDatabaseBusy(t, response.Result())
	if failed := logs.Lines("API handler failed"); failed != "" {
		t.Fatalf("the write was logged as a fault of the server's:\n%s", failed)
	}
	if logs.Lines("request found the database busy") == "" {
		t.Fatalf("no line says the write found the database busy; the log reads:\n%s", logs.String())
	}
}

// A write route's statement that runs outside any transaction commits itself, so a database
// that stops answering it leaves an outcome nobody knows: the server sent the INSERT and never
// heard back, exactly as it never hears back from a COMMIT it sent. It is answered 500
// COMMIT_OUTCOME_UNKNOWN with no Retry-After and an ERROR line naming the unknown outcome, and
// never the retryable 503 the two tests above get: a client that sent this again could insert,
// update or delete twice. The header identity's record of the person a request names is one of
// the handful of such statements (store.PgPeopleStore.Record, an INSERT on store.Pool), which a
// write route runs before anything else of its own.
func TestAWriteStatementOutsideATransactionTheDatabaseDropsIsAnOutcomeNobodyKnows(t *testing.T) {
	// Not parallel: it swaps the default logger (captureDebugLog, logtest.SetDefault).
	const login = "stalled-writer@example.com"
	socket := storetest.NewStalledSocket(store.RequestsPool)
	logs := captureDebugLog(t)
	handler, _, _ := newTestServer(t, testServerOptions{dialRequestPool: socket.Dial, settle: time.Hour})

	socket.StallAfter(login)
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": "STALL", "name": "Stalled"}, login)

	if !socket.Fired() {
		t.Fatal("the socket never timed out, so the person's record was served as any other")
	}
	assertOutcomeUnknown(t, response.Result())
	if busy := logs.Lines("request found the database busy"); busy != "" {
		t.Fatalf("the write was offered as retryable:\n%s", busy)
	}
	unknown := logs.Lines("its outcome is unknown")
	if !strings.Contains(unknown, "level=ERROR") || !strings.Contains(unknown, "a statement of this write") {
		t.Fatalf("logged %q, want an ERROR line naming the statement whose outcome is unknown", unknown)
	}
}

// A write whose BEGIN the database stops answering committed nothing: the transaction it would
// have opened holds no statement of the write, and whether the database opened it or not, it
// rolls back with the connection. So that write is refused 503 DATABASE_BUSY with Retry-After,
// as any other call that left nothing behind is, and never 500 COMMIT_OUTCOME_UNKNOWN: naming
// an unknown outcome there would tell a client to go and read what a write that ran nothing may
// have written. The pool knows this of its own calls - an acquire, a ping and a BEGIN commit
// nothing, where a statement it runs outside a transaction commits itself (store's
// commitsNothing).
//
// The stall is armed on the BEGIN message itself, so it is this write's transaction that stalls
// and no other call of the pool (storetest.SimpleQuery; pgx sends the BEGIN of a transaction with
// no options as the simple query `begin`).
func TestAWriteWhoseBeginTheDatabaseStopsAnsweringIsRefusedDatabaseBusy(t *testing.T) {
	// Not parallel: it swaps the default logger (captureDebugLog, logtest.SetDefault).
	socket := storetest.NewStalledSocket(store.RequestsPool)
	logs := captureDebugLog(t)
	handler, _, _ := newTestServer(t, testServerOptions{dialRequestPool: socket.Dial, settle: time.Hour})
	issue := createInteractionIssue(t, handler, "TEST", "The database stops answering a BEGIN", "A spec")

	socket.StallAfterSent(storetest.SimpleQuery("begin"))
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
		map[string]any{"body": "A comment whose transaction never opened"}, "alice")

	if !socket.Fired() {
		t.Fatal("the socket never timed out, so the write's BEGIN was answered as any other")
	}
	assertDatabaseBusy(t, response.Result())
	if unknown := logs.Lines("its outcome is unknown"); unknown != "" {
		t.Fatalf("the stalled BEGIN was reported as an outcome nobody knows:\n%s", unknown)
	}
	busy := logs.Lines("request found the database busy")
	if !strings.Contains(busy, `reason="database stalled"`) || strings.Contains(busy, "commits nothing") {
		t.Fatalf("logged %q, want a line naming the stall the server read and none of the handler's error", busy)
	}
}

// lockTables takes an access exclusive lock on tables in a transaction of the test's own, so
// every read of them waits until the returned release runs; the test's end releases it too.
func lockTables(t *testing.T, database *store.Store, tables string) func() {
	t.Helper()
	ctx := context.Background()
	locker, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatalf("connect the table locker: %v", err)
	}
	t.Cleanup(func() { _ = locker.Close(context.Background()) })
	locked, err := locker.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the table lock: %v", err)
	}
	release := func() { _ = locked.Rollback(context.Background()) }
	t.Cleanup(release)
	if _, err := locked.Exec(ctx, `lock table `+tables+` in access exclusive mode`); err != nil {
		t.Fatalf("lock %s: %v", tables, err)
	}
	return release
}

// The delivery timeline runs its reads side by side, at most two at once (deliveryReadLimit), so
// one timeline holds at most two of the request pool's connections. Every read is held on a table
// lock the test takes, so each read in flight holds its connection until the test lets go.
func TestTheDeliveryTimelineHoldsAtMostTwoConnections(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	ctx := context.Background()
	if _, err := delivery.PutSettings(ctx, database.Pool, delivery.DeliverySettings{
		DeployRepo: "acme/widgets", DeployWorkflowPath: ".github/workflows/deploy.yml",
		ProductionJobNames: []string{"widgets-release / widgets-release"}, PRChecksWorkflowPath: ".github/workflows/pr-checks.yml",
		PopulationAuthors: []string{"octocat"},
	}, model.Actor{Kind: "system", ID: "test"}); err != nil {
		t.Fatalf("seed delivery settings: %v", err)
	}
	release := lockTables(t, database, "delivery_pull_requests, delivery_runs")

	responses := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		responses <- sessionRequest(t, handler, http.MethodGet, "/api/v1/delivery/timeline", nil)
	}()
	waitForAcquiredConns(t, database, 2)
	highWater := database.Pool.Stat().AcquiredConns()
	for range 50 {
		time.Sleep(5 * time.Millisecond)
		highWater = max(highWater, database.Pool.Stat().AcquiredConns())
	}
	release()
	if response := awaitResponse(t, responses); response.Code != http.StatusOK {
		t.Fatalf("timeline: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
	if highWater != 2 {
		t.Fatalf("the timeline held %d request connections at once, want 2", highWater)
	}
}
