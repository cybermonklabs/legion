//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

const inFlightSettleDelay = 400 * time.Millisecond

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // the test must take the issue's lock before the edit's timer fires, inFlightSettleDelay after the edit, and load could stretch the steps between past that.
func TestSIGTERMWhileARequestHoldsHTTPShutdownStillSettlesTheOwedDocument(t *testing.T) {
	database := storetest.Open(t)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		SettleDelay: inFlightSettleDelay,
		Env:         map[string]string{"DISPATCH_TEST_HTTP_DRAIN": quickHTTPDrain.String()},
	})
	process.waitHealthy(t)
	key, artifactID := process.createIssue(t)
	process.editOwingSettlement(t, database, artifactID)
	edited := time.Now()

	holder := lockIssue(t, database, key)
	go func() {
		_, _ = process.renameIssue(key, "Renamed")
	}()
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("Dispatch's output:\n%s", process.Output.String())
		}
	})
	titlePID := waitForRenameBehind(t, database, holder)
	t.Logf("the title change queued behind the issue lock %v after the edit", time.Since(edited))
	timer := testwait.Until(t, "the edit's settlement timer to queue its named settlement behind the issue lock beside the title change (its backend PIDs)", func() ([]uint32, bool) {
		pids, err := storetest.SessionsBehind(context.Background(), database, holder, docs.SettlementApplicationName, store.OwnerLockStatement)
		if err != nil {
			t.Fatal(err)
		}
		if len(pids) == 0 && !settlementOwed(t, database, artifactID) {
			number, _, _ := latestVersion(t, database, artifactID)
			t.Fatalf("the edit's settlement timer fired and its settlement committed before the row took the issue's lock: "+
				"the document owes no settlement %v after the edit, its latest version is %d, and no settlement waits on the lock, "+
				"so the signal would find nothing owed (inFlightSettleDelay %v is shorter than the row's steps from the edit to the lock)",
				time.Since(edited), number, inFlightSettleDelay)
		}
		if len(pids) > 1 {
			t.Fatalf("before SIGTERM, settlement backends %v queue behind the issue lock, want exactly the timer's one settlement", pids)
		}
		return pids, len(pids) == 1
	})
	timerPID := timer[0]
	t.Logf("the edit's settlement queued behind the issue lock %v after the edit", time.Since(edited))

	signalled := process.Terminate(t)
	process.awaitLoggedLine(t, logLine("dispatch: settle documents with requests still in flight"))
	t.Logf("the document service started with the request in flight %v after SIGTERM", time.Since(signalled))
	notTimer := func(pid uint32) bool { return pid != timerPID }
	waiting := testwait.Until(t, "Shutdown's named settlement to queue behind the issue lock on a backend other than the timer's (the settlement backend PIDs)", func() ([]uint32, bool) {
		pids, err := storetest.SessionsBehind(context.Background(), database, holder, docs.SettlementApplicationName, store.OwnerLockStatement)
		if err != nil {
			t.Fatal(err)
		}
		queued := slices.ContainsFunc(pids, notTimer)
		if !queued {
			output := process.Output.String()
			for _, stopped := range []string{"stop document settlement before durable append drain", "document settlement stopped at the shutdown budget"} {
				if strings.Contains(output, stopped) {
					t.Fatalf("Shutdown's drain budget stopped its settlement before it queued behind the issue lock (%q, with settlement backends %v behind the lock)", stopped, pids)
				}
			}
		}
		return pids, queued
	})
	shutdownPID := waiting[slices.IndexFunc(waiting, notTimer)]
	if titlePID == timerPID || titlePID == shutdownPID || timerPID == shutdownPID {
		t.Fatalf("the title change, timer's settlement and Shutdown's settlement must use different backends, got %d, %d and %d", titlePID, timerPID, shutdownPID)
	}
	t.Logf("the title change pid %d", titlePID)
	t.Logf("the timer's settlement pid %d", timerPID)
	t.Logf("Shutdown's settlement pid %d", shutdownPID)
	if err := holder.Rollback(context.Background()); err != nil {
		t.Fatalf("release the issue lock: %v", err)
	}
	process.WaitExit(t, "SIGTERM")
	t.Logf("released the issue lock with settlement backends %v waiting; exited %v after SIGTERM", waiting, time.Since(signalled))
	process.checkSettledAtShutdown(t, database, artifactID)
}

func TestSIGTERMWhileAWriteWaitsOnALockCommitsItAndAnswersBeforeExit(t *testing.T) {
	t.Parallel()
	const grace = 20 * time.Second
	const lockHeldAfterSIGTERM = grace - 3*time.Second
	database := storetest.Open(t)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		Env: map[string]string{"DISPATCH_TEST_STOP_GRACE": grace.String()},
	})
	process.waitHealthy(t)
	key, artifactID := process.createIssue(t)
	waitForSettlementOwed(t, database, artifactID, false)

	holder := lockIssue(t, database, key)
	type answer struct {
		status int
		err    error
	}
	answered := make(chan answer, 1)
	go func() {
		status, err := process.renameIssue(key, "Committed after the lock")
		answered <- answer{status, err}
	}()
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("Dispatch's output:\n%s", process.Output.String())
		}
	})
	waitForRenameBehind(t, database, holder)

	signalled := process.Terminate(t)
	process.awaitLoggedLine(t, logLine("dispatch: settle documents with requests still in flight"))
	if drained, limit := time.Since(signalled), (httpDrainWithin(grace)+httpDrainBeforeDocuments)/2; drained >= limit {
		t.Fatalf("the HTTP drain gave up on the held write %s after SIGTERM, want under %s: DISPATCH_TEST_STOP_GRACE=%s "+
			"drains for %s, a deployment's grace for %s", drained.Round(time.Millisecond), limit, grace, httpDrainWithin(grace), httpDrainBeforeDocuments)
	}
	testwait.Quiet(t, "Dispatch's exit", process.Exited, time.Until(signalled.Add(lockHeldAfterSIGTERM)),
		"no state shows whether a shutdown bound gives up on the held write. Releasing the lock, the only later action, ends that write")
	if err := holder.Rollback(context.Background()); err != nil {
		t.Fatalf("release the issue lock: %v", err)
	}
	process.WaitExit(t, "SIGTERM")
	exited := process.ExitedAt().Sub(signalled)
	t.Logf("exited %v after SIGTERM", exited)
	if exited > grace {
		t.Errorf("Dispatch exited %s after SIGTERM, want an exit within DISPATCH_TEST_STOP_GRACE=%s once the held write commits",
			exited.Round(time.Millisecond), grace)
	}
	got := testwait.Receive(t, "the title change's answer", answered)
	if got.err != nil || got.status != http.StatusOK {
		t.Errorf("the title change answered %d (%v), want 200", got.status, got.err)
	}
	var lines []string
	for _, line := range accesslogtest.Lines(process.Output.String()) {
		if accesslogtest.Field(line, "method") == http.MethodPatch && accesslogtest.Field(line, "path") == "/api/v1/issues/"+key {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 || accesslogtest.Field(lines[0], "status") != "200" {
		t.Errorf("the title change that Dispatch answered after SIGTERM has the request lines %q, want one with status 200", lines)
	}
	var title string
	if err := database.Pool.QueryRow(context.Background(), `select title from issues where key = $1`, key).Scan(&title); err != nil {
		t.Fatalf("read the issue's title: %v", err)
	}
	if title != "Committed after the lock" {
		t.Errorf("the issue's title is %q, want the write that waited on the lock, %q", title, "Committed after the lock")
	}
	if code := process.Cmd.ProcessState.ExitCode(); code != 0 {
		t.Errorf("Dispatch exited %d after SIGTERM, want 0", code)
	}
}

// heldUntil is where this package's SIGTERM case held its write before DISPATCH_TEST_STOP_GRACE:
// 27 s into a deployment's 30 s grace, past the exit deadline (25 s).
const heldUntil = stopGrace - 3*time.Second

// answerHeld is how long the held write's answer waits at its first byte for the shutdown to
// return first, which it does where it stops waiting for the request once its write commits.
const answerHeld = time.Second

// A write that waits on a lock through a deployment's stop grace, released heldUntil (27 s) in,
// after the exit deadline, where this package's SIGTERM case held it before
// DISPATCH_TEST_STOP_GRACE, commits and answers 200 before the shutdown returns.
//
// The write is a title change through the server's router, served by newHTTPServer, and it waits
// on the issue's owner lock that another transaction holds, as in the SIGTERM case (lockIssue).
// The shutdown's own bounds run on a fake clock: the HTTP drain (11 s), the document service's
// budget, which ends at the exit deadline (25 s), and its wait for an outbox still stopping, also
// at the exit deadline. The fake starts heldUntil before the real clock, so the exit deadline has
// passed on the real clock too, where the test arms it as serveUntilStopped does: the NATS exit
// (the router's ArmExit) and the lease exit (Pool.ArmLeaseExit). The test waits out none of the
// 30 s.
//
// A bound on the real clock ends a wait on a deployment where the fake clock does not reach it:
// heldWriteBounds reads, where the write's lock statement starts, the statement_timeout,
// lock_timeout and transaction_timeout in force and its context's deadline, and each must be
// absent or outlast heldUntil, as must the server's WriteTimeout.
//
// The order is read from one counter, not from two clocks: the handler takes a number once it
// returns, the shutdown once it returns. The write's answer waits at its first byte for answerHeld
// or for the shutdown's return, so a shutdown that does not wait for the request returns first.
func TestShutdownAtADeploymentsGraceWaitsForAWriteReleasedAfterTheExitDeadline(t *testing.T) {
	t.Parallel()
	const renamed = "Committed after the exit deadline"
	database := storetest.Open(t)
	bounds := &heldWriteBounds{}
	served := storetest.TracedStore(t, database, bounds)
	boot, err := resolveBootConfig(envGetter(headerIdentityEnvironment(nil)))
	if err != nil {
		t.Fatal(err)
	}
	broker := events.NewBroker()
	documentService := docs.New(docs.Deps{Store: served, Events: broker})
	lifetime, sigterm := context.WithCancel(context.Background())
	appCtx, err := appContextFor(t, boot, routes.AppContextOptions{
		Store: served, Docs: documentService, Events: broker, Lifetime: lifetime,
		People: peoplestore.NewPgPeopleStore(served.Pool, testSigningKey, nil),
	})
	if err != nil {
		sigterm()
		t.Fatalf("build the router: %v", err)
	}
	router, background := routes.New(appCtx, app.MountAPI, roles.All)
	var order, returnedAt atomic.Int64
	front := &heldAnswer{order: &order, answering: make(chan struct{}), release: make(chan struct{})}
	// clock.Deadline{} as serve passes it (startup_http.go), so the server is production's.
	server := newHTTPServer(front.wrap(dispatchHandler(router, metrics.New(), served, nil, clock.Deadline{}, natsHealth{}, nil, nil, "", nil, nil, issuers{}, nil)), time.Now, nil)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		sigterm()
		t.Fatal(err)
	}
	startServing(t.Context(), sigterm, server, listener)
	// Cleanups run last first: the answer's release, the lock's (lockIssue), the shutdown's return,
	// then the server and the router's background work, so no failure leaves one waiting on another.
	t.Cleanup(func() {
		sigterm()
		_ = server.Close()
		testwait.Returns(t, "the router's background work to end once the test's lifetime ended", background.Wait)
	})
	shutdownReturned := make(chan struct{})
	var shutdownStarted atomic.Bool
	t.Cleanup(func() {
		if shutdownStarted.Load() {
			testwait.ReceiveInCleanup(t, "the shutdown to return once the lock and the answer were released", shutdownReturned)
		}
	})

	base := "http://" + listener.Addr().String()
	call := func(method, path, body string) (int, []byte, error) {
		request, err := http.NewRequestWithContext(context.Background(), method, base+path, strings.NewReader(body))
		if err != nil {
			return 0, nil, err
		}
		request.Header = asUser(dispatchTestLogin)
		request.Header.Set("Content-Type", "application/json")
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			return 0, nil, err
		}
		defer response.Body.Close()
		answer, err := io.ReadAll(response.Body)
		return response.StatusCode, answer, err
	}
	if status, answer, err := call(http.MethodPost, "/api/v1/projects", `{"key":"HELD","name":"Held at shutdown"}`); err != nil || status != http.StatusCreated {
		t.Fatalf("create the project: %d %s (%v), want 201", status, answer, err)
	}
	status, answer, err := call(http.MethodPost, "/api/v1/issues", `{"project":"HELD","title":"Before the lock"}`)
	var created struct {
		Key string `json:"key"`
	}
	if err != nil || status != http.StatusCreated || json.Unmarshal(answer, &created) != nil || created.Key == "" {
		t.Fatalf("create the issue: %d %s (%v), want 201 with its key", status, answer, err)
	}
	key := created.Key
	front.path.Store(new("/api/v1/issues/" + key))

	holder := lockIssue(t, database, key)
	t.Cleanup(front.releaseAnswer)
	type reply struct {
		status int
		err    error
	}
	answered := make(chan reply, 1)
	go func() {
		status, _, err := call(http.MethodPatch, "/api/v1/issues/"+key, `{"title":"`+renamed+`"}`)
		answered <- reply{status, err}
	}()
	waitForRenameBehind(t, database, holder)

	sigterm()
	began := time.Now().Add(-heldUntil)
	fake := clocktest.New(began)
	exitDeadline := began.Add(stopGrace - shutdownExitReserve)
	background.ArmExit(exitDeadline)
	served.Pool.ArmLeaseExit(exitDeadline)
	outboxStopping := make(chan struct{})
	shutdownStarted.Store(true)
	go func() {
		defer close(shutdownReturned)
		shutdown(fake, server, documentService, served.Pool, background.Wait, func() {}, func() {}, outboxStopping, httpDrainBeforeDocuments, exitDeadline, shutdownProbes(0))
		returnedAt.Store(order.Add(1))
	}()
	fake.AwaitArmedAt(t, "the HTTP drain's bound", began.Add(httpDrainBeforeDocuments))
	fake.Set(began.Add(httpDrainBeforeDocuments))
	fake.AwaitArmedAt(t, "the document service's budget, which ends at the exit deadline", exitDeadline)
	fake.Set(began.Add(heldUntil))
	testwait.Quiet(t, "the shutdown's return", shutdownReturned, time.Second,
		"no state shows whether a bound of a deployment's grace gives up on the write that waits on the lock. Releasing the lock, the only later action, ends that write")
	select {
	case got := <-answered:
		t.Fatalf("the write was answered (%d, %v) before the lock's release, %s into a deployment's grace", got.status, got.err, heldUntil)
	default:
	}
	if err := holder.Rollback(context.Background()); err != nil {
		t.Fatalf("release the issue's lock: %v", err)
	}
	testwait.Receive(t, "the write's answer to reach its first byte", front.answering)
	var title string
	if err := database.Pool.QueryRow(context.Background(), `select title from issues where key = $1`, key).Scan(&title); err != nil {
		t.Fatalf("read the issue's title: %v", err)
	}
	if title != renamed {
		t.Errorf("the issue's title is %q as the write answers, want the write that waited on the lock committed, %q", title, renamed)
	}
	_, _ = testwait.Within(shutdownReturned, answerHeld)
	front.releaseAnswer()
	got := testwait.Receive(t, "the write's answer", answered)
	if got.err != nil || got.status != http.StatusOK {
		t.Fatalf("the write released %s into a deployment's grace answered %d (%v), want 200", heldUntil, got.status, got.err)
	}
	testwait.Receive(t, "the shutdown to return once the write answered", shutdownReturned)
	if handled, returned := front.handled.Load(), returnedAt.Load(); handled == 0 || returned < handled {
		t.Fatalf("the shutdown returned as number %d and the write's handler as number %d, want the handler first: the shutdown stopped waiting for a request that was still answering", returned, handled)
	}
	if server.WriteTimeout != 0 && server.WriteTimeout <= heldUntil {
		t.Errorf("the server ends an answer's write %s after its request, which cuts the answer of a write held %s into a deployment's grace", server.WriteTimeout, heldUntil)
	}
	bounds.requireOutlast(t, heldUntil)
}

// heldAnswer stands in front of the server's handler for the held write, the request to path: it
// marks that request's context for heldWriteBounds, holds its answer at the first byte until
// releaseAnswer, and takes a number from order once the handler has returned.
type heldAnswer struct {
	path      atomic.Pointer[string]
	order     *atomic.Int64
	handled   atomic.Int64
	answering chan struct{}
	release   chan struct{}
	reached   sync.Once
	released  sync.Once
}

func (h *heldAnswer) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if path := h.path.Load(); path == nil || r.Method != http.MethodPatch || r.URL.Path != *path {
			next.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(&heldAnswerWriter{ResponseWriter: w, hold: h.hold}, r.WithContext(context.WithValue(r.Context(), heldWriteKey{}, true)))
		h.handled.Store(h.order.Add(1))
	})
}

func (h *heldAnswer) hold() {
	h.reached.Do(func() {
		close(h.answering)
		<-h.release
	})
}

func (h *heldAnswer) releaseAnswer() { h.released.Do(func() { close(h.release) }) }

type heldAnswerWriter struct {
	http.ResponseWriter
	hold func()
}

func (w *heldAnswerWriter) WriteHeader(status int) {
	w.hold()
	w.ResponseWriter.WriteHeader(status)
}

func (w *heldAnswerWriter) Write(body []byte) (int, error) {
	w.hold()
	return w.ResponseWriter.Write(body)
}

func (w *heldAnswerWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

type heldWriteKey struct{}

// heldWriteBounds reads, where a lock statement of the held write (the request heldAnswer marks)
// starts, each bound that ends its wait on the real clock: the statement_timeout, lock_timeout and
// transaction_timeout in force, and its context's deadline.
type heldWriteBounds struct {
	mu       sync.Mutex
	read     []heldWriteBound
	failures []string
}

type heldWriteBound struct {
	statement, lock, transaction time.Duration
	deadline                     bool
	left                         time.Duration
}

const heldWriteBoundsRead = `select
	(select setting::bigint from pg_settings where name = 'statement_timeout'),
	(select setting::bigint from pg_settings where name = 'lock_timeout'),
	coalesce((select setting::bigint from pg_settings where name = 'transaction_timeout'), 0)`

func (b *heldWriteBounds) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(heldWriteKey{}) == true && data.SQL == store.OwnerLockStatement {
		b.readAt(ctx, conn, nil)
	}
	return ctx
}

func (*heldWriteBounds) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (b *heldWriteBounds) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if ctx.Value(heldWriteKey{}) != true {
		return ctx
	}
	for at, queued := range data.Batch.QueuedQueries {
		if queued.SQL == store.OwnerLockStatement {
			b.readAt(ctx, conn, data.Batch.QueuedQueries[:at])
			break
		}
	}
	return ctx
}

func (*heldWriteBounds) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*heldWriteBounds) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// readAt reads the bounds the lock statement starts under. Where its batch sends statements before
// it (store.QueueLockWait's save and lift of the statement_timeout), it runs them again in a
// savepoint, reads, and rolls the savepoint back, so the transaction goes on as it would have.
func (b *heldWriteBounds) readAt(ctx context.Context, conn *pgx.Conn, before []*pgx.QueuedQuery) {
	read := heldWriteBound{}
	if deadline, ok := ctx.Deadline(); ok {
		read.deadline, read.left = true, time.Until(deadline)
	}
	err := readHeldWriteSettings(ctx, conn, before, &read)
	b.mu.Lock()
	defer b.mu.Unlock()
	if err != nil {
		b.failures = append(b.failures, err.Error())
		return
	}
	b.read = append(b.read, read)
}

func readHeldWriteSettings(ctx context.Context, conn *pgx.Conn, before []*pgx.QueuedQuery, read *heldWriteBound) (err error) {
	if len(before) > 0 {
		if status := conn.PgConn().TxStatus(); status != 'T' {
			return fmt.Errorf("the lock statement's batch runs with transaction status %q, where the statements it sends first cannot be run again and rolled back", status)
		}
		if _, err := conn.Exec(ctx, `savepoint held_write_bounds`); err != nil {
			return fmt.Errorf("open the reading's savepoint: %w", err)
		}
		defer func() {
			if _, undo := conn.Exec(ctx, `rollback to savepoint held_write_bounds; release savepoint held_write_bounds`); undo != nil && err == nil {
				err = fmt.Errorf("roll the reading's savepoint back: %w", undo)
			}
		}()
		for _, queued := range before {
			if !strings.HasPrefix(queued.SQL, "select pg_catalog.set_config(") && !strings.HasPrefix(queued.SQL, "select set_config(") {
				return fmt.Errorf("the lock statement's batch sends %q before it, which this reading does not run again", queued.SQL)
			}
			if _, err := conn.Exec(ctx, queued.SQL, queued.Arguments...); err != nil {
				return fmt.Errorf("run %q again in the reading's savepoint: %w", queued.SQL, err)
			}
		}
	}
	var statement, lock, transaction int64
	if err := conn.QueryRow(ctx, heldWriteBoundsRead).Scan(&statement, &lock, &transaction); err != nil {
		return fmt.Errorf("read the bounds in force: %w", err)
	}
	read.statement, read.lock, read.transaction = time.Duration(statement)*time.Millisecond, time.Duration(lock)*time.Millisecond, time.Duration(transaction)*time.Millisecond
	return nil
}

// requireOutlast fails unless a lock statement of the held write was read and each bound read
// there is absent (zero, or no deadline) or outlasts outlast.
func (b *heldWriteBounds) requireOutlast(t *testing.T, outlast time.Duration) {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, failure := range b.failures {
		t.Errorf("read the bounds of the held write's lock statement: %s", failure)
	}
	if len(b.read) == 0 {
		t.Fatalf("no lock statement of the held write was read (failures: %d), so no bound on its wait was checked", len(b.failures))
	}
	for _, read := range b.read {
		for _, setting := range []struct {
			name  string
			bound time.Duration
		}{{"statement_timeout", read.statement}, {"lock_timeout", read.lock}, {"transaction_timeout", read.transaction}} {
			if setting.bound != 0 && setting.bound <= outlast {
				t.Errorf("the held write's lock statement starts under %s %s, which ends its wait before %s: a write held that long in a deployment's grace fails", setting.name, setting.bound, outlast)
			}
		}
		if read.deadline && read.left <= outlast {
			t.Errorf("the held write's lock statement starts with %s left on its context, which ends its wait before %s: a write held that long in a deployment's grace fails", read.left.Round(time.Millisecond), outlast)
		}
	}
}
