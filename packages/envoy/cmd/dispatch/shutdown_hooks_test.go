//go:build testhooks

package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/safedeletehooks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

const inFlightSettleDelay = 400 * time.Millisecond

const (
	outsideTurnMessage  = outsideTurnLine
	outsideFenceMessage = outsideFenceLine
)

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

// TestSIGTERMWhileAWriteWaitsOnALockCommitsItAndAnswersBeforeExit runs alone in
// dispatch_waiting_write_stop_test: it holds a write for 17 s after SIGTERM, and after another slow
// test the shared deadline can leave it too little time for that.
func TestSIGTERMWhileAWriteWaitsOnALockCommitsItAndAnswersBeforeExit(t *testing.T) {
	t.Parallel()
	const grace = 20 * time.Second
	const lockHeldAfterSIGTERM = grace - 3*time.Second
	database := storetest.Open(t)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		Env: map[string]string{"DISPATCH_TEST_STOP_GRACE": grace.String()},
	})
	process.waitHealthy(t)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("Dispatch's output:\n%s", process.Output.String())
		}
	})
	key, answered, release := holdRename(t, process, database)

	signalled := process.Terminate(t)
	process.awaitLoggedLine(t, logLine("dispatch: settle documents with requests still in flight"))
	if drained, limit := time.Since(signalled), httpDrainWithin(grace)+2*time.Second; drained >= limit {
		t.Fatalf("the HTTP drain gave up on the held write %s after SIGTERM, want under %s: DISPATCH_TEST_STOP_GRACE=%s "+
			"drains for %s, a deployment's grace for %s", drained.Round(time.Millisecond), limit, grace, httpDrainWithin(grace), httpDrainBeforeDocuments)
	}
	testwait.Quiet(t, "Dispatch's exit", process.Exited, time.Until(signalled.Add(lockHeldAfterSIGTERM)),
		"no state shows whether a shutdown bound gives up on the held write. Releasing the lock, the only later action, ends that write")
	release()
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
	if title != renamedWhileTheStopWaits {
		t.Errorf("the issue's title is %q, want the write that waited on the lock, %q", title, renamedWhileTheStopWaits)
	}
	if code := process.Cmd.ProcessState.ExitCode(); code != 0 {
		t.Errorf("Dispatch exited %d after SIGTERM, want 0", code)
	}
}

const heldUntil = stopGrace - 3*time.Second

const answerHeld = time.Second

// A write that waits on a lock through a deployment's stop grace, released heldUntil (27 s) in,
// after the exit deadline, commits and answers 200 before the shutdown returns.
//
// The title change uses the same HTTP server as a process (startupState.httpServer) and waits
// on the issue's owner lock in another transaction (holdRenameOf). The shutdown uses the
// deployment's budgets on a fake clock: an 11 s HTTP drain and 14 s for the document service,
// with the outbox wait bounded by the same 25 s exit deadline. The fake starts heldUntil
// before the real clock, so the NATS and lease exit deadlines have also passed on the real
// clock when the test releases the lock.
//
// A bound on the real clock ends a wait on a deployment where the fake clock does not reach it:
// heldWriteBounds reads, where the write's lock statement starts, the statement_timeout,
// lock_timeout and transaction_timeout in force and its context's deadline, and each must be
// absent or outlast heldUntil. The test's listener records the write deadline before the
// first response header reaches the HTTP boundary. The boundary starts its whole-answer
// budget at header commitment, after the request has finished waiting on the lock.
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
	state := &startupState{boot: boot, met: metrics.New()}
	handler := dispatchHandler(router, state.met, served, nil, clock.Deadline{}, natsHealth{}, nil, nil, "", nil, issuers{}, nil)
	server := state.httpServer(front.wrap(handler), nil)
	tcp, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		sigterm()
		t.Fatal(err)
	}
	listener := &deadlineListener{Listener: tcp}
	front.connections = listener
	serveErr := startServing(t.Context(), sigterm, server, listener)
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

	client := &dispatchProcess{port: tcp.Addr().(*net.TCPAddr).Port}
	key, _ := client.createIssue(t)
	front.path.Store(new("/api/v1/issues/" + key))
	t.Cleanup(front.releaseAnswer)
	answered, releaseLock := holdRenameOf(t, client, database, key, renamed)

	sigterm()
	began := time.Now().Add(-heldUntil)
	fake := clocktest.New(began)
	progress := stopProgressOn(t, fake)
	outboxStopping := make(chan struct{})
	t.Cleanup(func() { close(outboxStopping) })
	var armed, stopAt time.Time
	var stopErr error
	shutdownStarted.Store(true)
	go func() {
		defer close(shutdownReturned)
		stopAt, stopErr = serveUntilStopped(lifetime, sigterm, serveErr, nil,
			func(exitDeadline time.Time) { armed = exitDeadline; background.ArmExit(exitDeadline) }, shutdownPlan{
				progress: progress, server: server, documents: documentService, pool: served.Pool,
				background:    []stopStep{{"background work of the API", background.Wait}},
				stopAdmission: background.Stop, running: background.Running, deregister: func() {},
				outboxStopped: outboxStopping, probes: shutdownProbes(0),
			})
		returnedAt.Store(order.Add(1))
	}()
	fake.AwaitArmedAt(t, "the HTTP drain's bound", began.Add(httpDrainBeforeDocuments))
	fake.Set(began.Add(httpDrainBeforeDocuments))
	fake.AwaitArmedAt(t, "the document service's budget, which ends at the exit deadline", began.Add(stopGrace-shutdownExitReserve))
	fake.Set(began.Add(heldUntil))
	testwait.Quiet(t, "the shutdown's return", shutdownReturned, time.Second,
		"no state shows whether a bound of a deployment's grace gives up on the write that waits on the lock. Releasing the lock, the only later action, ends that write")
	select {
	case got := <-answered:
		t.Fatalf("the write was answered (%d, %v) before the lock's release, %s into a deployment's grace", got.status, got.err, heldUntil)
	default:
	}
	releaseLock()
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
	if exitDeadline := began.Add(stopGrace - shutdownExitReserve); stopErr != nil || !stopAt.Equal(exitDeadline) || !armed.Equal(exitDeadline) {
		t.Errorf("serveUntilStopped returned (%s, %v) and armed the NATS exit at %s, want the exit deadline %s for both and no error",
			stopAt.Sub(began), stopErr, armed.Sub(began), exitDeadline.Sub(began))
	}
	if !front.recorded {
		t.Fatalf("the write's connection (%s) is not one the test's listener accepted, so its write deadline was not read", front.remote)
	}
	if deadline := front.writeDeadline; !deadline.IsZero() && deadline.Sub(front.started) <= heldUntil {
		t.Errorf("the write's connection ends its answer's write %s after the request reached the handler, which cuts the answer of a write held %s into a deployment's grace",
			deadline.Sub(front.started).Round(time.Millisecond), heldUntil)
	}
	bounds.requireOutlast(t, heldUntil)
}

type heldAnswer struct {
	path          atomic.Pointer[string]
	order         *atomic.Int64
	handled       atomic.Int64
	answering     chan struct{}
	release       chan struct{}
	reached       sync.Once
	released      sync.Once
	connections   *deadlineListener
	remote        string
	started       time.Time
	writeDeadline time.Time
	recorded      bool
}

func (h *heldAnswer) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if path := h.path.Load(); path == nil || r.Method != http.MethodPatch || r.URL.Path != *path {
			next.ServeHTTP(w, r)
			return
		}
		started := time.Now()
		hold := func() { h.hold(r.RemoteAddr, started) }
		next.ServeHTTP(&heldAnswerWriter{ResponseWriter: w, hold: hold}, r.WithContext(context.WithValue(r.Context(), heldWriteKey{}, true)))
		h.handled.Store(h.order.Add(1))
	})
}

func (h *heldAnswer) hold(remote string, started time.Time) {
	h.reached.Do(func() {
		h.remote, h.started = remote, started
		h.writeDeadline, h.recorded = h.connections.writeDeadline(remote)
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

type deadlineListener struct {
	net.Listener
	accepted sync.Map
}

func (l *deadlineListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	recorded := &deadlineConn{Conn: conn}
	l.accepted.Store(conn.RemoteAddr().String(), recorded)
	return recorded, nil
}

func (l *deadlineListener) writeDeadline(remote string) (time.Time, bool) {
	conn, ok := l.accepted.Load(remote)
	if !ok {
		return time.Time{}, false
	}
	return conn.(*deadlineConn).lastWriteDeadline(), true
}

type deadlineConn struct {
	net.Conn
	mu            sync.Mutex
	writeDeadline time.Time
}

func (c *deadlineConn) SetDeadline(t time.Time) error {
	c.recordWriteDeadline(t)
	return c.Conn.SetDeadline(t)
}

func (c *deadlineConn) SetWriteDeadline(t time.Time) error {
	c.recordWriteDeadline(t)
	return c.Conn.SetWriteDeadline(t)
}

func (c *deadlineConn) recordWriteDeadline(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.writeDeadline = t
}

func (c *deadlineConn) lastWriteDeadline() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.writeDeadline
}

type heldWriteKey struct{}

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
			if queued.SQL != store.SaveStatementTimeout && queued.SQL != store.LiftDefaultStatementTimeout {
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

//nolint:paralleltest // it swaps the process-wide default logger (logtest.SetDefault).
func TestAStopStoresAnEditThatCameBeforeTheOneItBuildsOn(t *testing.T) {
	database := storetest.Open(t)
	stopping := storetest.SecondProcess(t, database)
	var switches safedeletehooks.Switches
	stop := newHeldStopOf(t, stopping, docs.New(docs.Deps{
		Store: stopping, Events: events.NewBroker(), Identity: apitest.HeaderIdentity(stopping), Settle: apitest.PastTheRun,
		TestHooks: true, SafeDeleteHooks: &switches,
	}))
	stop.plan.background, stop.plan.probes.clock = nil, stop.clock
	artifactID := seedStopDocument(t, stopping, stop.plan.documents)
	page := apitest.ConnectBrowserPeer(t, stop.plan.documents, artifactID)
	switches.Set(safedeletehooks.Settings{ParkedAppendPause: artifactID})
	sendSecondEditAlone(t, page, "never sent", "came early")
	if _, err := page.Connection().AwaitAuthentication(t, strconv.Itoa(pmdoc.SchemaVersion())); err != nil {
		t.Fatalf("the room's answer to the sign-in that the page sent behind its edit: %v", err)
	}
	storedEdits := func() (stored int) {
		if err := database.Pool.QueryRow(context.Background(), `
			select count(*) from doc_updates where artifact_id = $1 and position(convert_to('came early', 'UTF8') in update) > 0`,
			artifactID).Scan(&stored); err != nil {
			t.Fatalf("count the stored rows that hold the early edit: %v", err)
		}
		return stored
	}

	stop.start()
	look := stopBegan.Add(documentShutdownTimeout)
	stop.clock.AwaitArmedAt(t, "the end of the time the stop gives open documents", look)
	stop.clock.Set(look)
	for look = look.Add(stop.plan.probes.pause); look.Before(stop.exitDeadline().Add(-5 * time.Second)); look = look.Add(stop.plan.probes.pause) {
		if awaitArmedUnlessReturned(t, stop.clock, stop.done, "the stop to look again", look) {
			t.Fatalf("the stop ended with %d stored rows that hold the early edit, before its save went on:\n%s", storedEdits(), stop.logged.String())
		}
		stop.clock.Set(look)
	}
	switches.Set(safedeletehooks.Settings{})
	testwait.Until(t, "the stop to store the early edit", func() (int, bool) {
		stored := storedEdits()
		return stored, stored == 1
	})
	for !awaitArmedUnlessReturned(t, stop.clock, stop.done, "the stop to look again or to end", look) {
		stop.clock.Set(look)
		look = look.Add(stop.plan.probes.pause)
	}
	if !look.Before(stop.exitDeadline()) {
		t.Fatalf("the stop ended only at its exit deadline, with the early edit stored:\n%s", stop.logged.String())
	}
}

func sendSecondEditAlone(t *testing.T, page *apitest.SyncedPeer, first, second string) {
	t.Helper()
	fragment := page.Doc.GetXmlFragment("prosemirror")
	edit := func(text string) []byte {
		var failed error
		update := docspeer.Transact(page.Doc, func(txn *crdt.Transaction) {
			failed = apitest.TreeChange(apitest.ParagraphAppended(t, text))(txn, fragment)
		})
		if failed != nil || update == nil {
			t.Fatalf("write %q in the page: %d bytes, %v", text, len(update), failed)
		}
		return update
	}
	edit(first)
	if err := page.Connection().Write(ygsync.EncodeUpdate(edit(second))); err != nil {
		t.Fatalf("send %q without the edit before it: %v", second, err)
	}
}

func seedStopDocument(t *testing.T, database *store.Store, documents *docs.Service) string {
	t.Helper()
	apitest.SeedPeople(t, database, "alice")
	apitest.SeedExec(t, database, "the project", `insert into projects (key, name, default_assignee) values ('STOP', 'Stop', 'alice')`)
	apitest.SeedExec(t, database, "the issue", `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('STOP-1', 'STOP', 1, 'A stop with an edit to store', '{"kind":"user","id":"alice"}', 'U')`)
	var artifactID string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('STOP-1', 'STOP', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}')
		returning id::text`).Scan(&artifactID); err != nil {
		t.Fatalf("seed the document: %v", err)
	}
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the document's first text: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := documents.Join(ctx, tx)
	defer ledger.Discard()
	if _, err := documents.SeedText(joined, artifactID, "Notes.", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("write the document's first text: %v", err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the document's first text: %v", err)
	}
	return artifactID
}
