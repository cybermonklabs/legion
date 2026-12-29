package api

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const turnPoolSize = 10

type turnCallKey struct{}

// turnCall is one request that the test sends, with what the observer of its process's pool saw of it.
type turnCall struct {
	turnRequest

	response *httptest.ResponseRecorder
	done     chan struct{}
	holds    *commitHold

	acquiring int
	conns     map[uint32]*turnTransaction
	gaveBack  bool
}

// turnTransaction is what one connection of a call has done since the call took it.
type turnTransaction struct {
	// locks says that it runs a statement that waits for a lock, and locked that one has ended.
	locks, locked bool
	rolledBack    bool
}

type turnRequest struct {
	name, method, target string
	body                 any
	login, key           string
}

// commitHold parks a request at the commit of its transaction, with every lock that it took.
type commitHold struct {
	reached, let chan struct{}
	reach, free  sync.Once
}

func (h *commitHold) release() { h.free.Do(func() { close(h.let) }) }

// turnObserver follows each turnCall through its pool: the connections that it waits for, takes
// and gives back, and the locks that it tries.
type turnObserver struct {
	mu    sync.Mutex
	byPID map[uint32]*turnCall
}

func turnCallOf(ctx context.Context) *turnCall {
	call, _ := ctx.Value(turnCallKey{}).(*turnCall)
	return call
}

func (o *turnObserver) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	if call := turnCallOf(ctx); call != nil {
		o.mu.Lock()
		call.acquiring++
		o.mu.Unlock()
	}
	return ctx
}

func (o *turnObserver) TraceAcquireEnd(ctx context.Context, _ *pgxpool.Pool, data pgxpool.TraceAcquireEndData) {
	call := turnCallOf(ctx)
	if call == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	call.acquiring--
	if data.Err == nil && data.Conn != nil {
		pid := data.Conn.PgConn().PID()
		call.conns[pid] = &turnTransaction{}
		o.byPID[pid] = call
	}
}

func (o *turnObserver) TraceRelease(_ *pgxpool.Pool, data pgxpool.TraceReleaseData) {
	o.mu.Lock()
	defer o.mu.Unlock()
	pid := data.Conn.PgConn().PID()
	call := o.byPID[pid]
	if call == nil {
		return
	}
	if transaction := call.conns[pid]; transaction.rolledBack {
		call.gaveBack = true
	}
	delete(call.conns, pid)
	delete(o.byPID, pid)
}

func (o *turnObserver) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	o.sent(conn, data.SQL)
	return ctx
}

func (o *turnObserver) TraceQueryEnd(_ context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	o.ended(conn, data.Err)
}

func (o *turnObserver) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if data.Batch != nil {
		for _, queued := range data.Batch.QueuedQueries {
			o.sent(conn, queued.SQL)
		}
	}
	return ctx
}

func (*turnObserver) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (o *turnObserver) TraceBatchEnd(_ context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	o.ended(conn, data.Err)
}

func (o *turnObserver) sent(conn *pgx.Conn, sql string) {
	statement := strings.ToLower(strings.TrimSpace(sql))
	var hold *commitHold
	o.mu.Lock()
	if call := o.byPID[conn.PgConn().PID()]; call != nil {
		transaction := call.conns[conn.PgConn().PID()]
		switch {
		case strings.HasPrefix(statement, "commit"):
			hold = call.holds
		case strings.HasPrefix(statement, "rollback"):
			transaction.rolledBack = true
		case strings.Contains(statement, "owner_lock('exclusive'"), strings.Contains(statement, "pg_advisory_xact_lock"):
			transaction.locks = true
		}
	}
	o.mu.Unlock()
	if hold != nil {
		hold.reach.Do(func() { close(hold.reached) })
		<-hold.let
	}
}

func (o *turnObserver) ended(conn *pgx.Conn, err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	pid := conn.PgConn().PID()
	if call := o.byPID[pid]; call != nil && call.conns[pid].locks {
		call.conns[pid].locks, call.conns[pid].locked = false, err == nil
	}
}

// holdsLock reads whether call holds a connection that has taken a lock.
func (o *turnObserver) holdsLock(call *turnCall) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, transaction := range call.conns {
		if transaction.locked {
			return true
		}
	}
	return false
}

// inMemory reads whether call found a lock busy, gave its connection back and holds none.
func (o *turnObserver) inMemory(call *turnCall) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return call.gaveBack && len(call.conns) == 0
}

// turnProcess is one Dispatch process: a handler on a pool of its own, which the observer follows.
type turnProcess struct {
	application string
	handler     http.Handler
	documents   *docs.Service
	store       *store.Store
	seen        *store.Store
	observer    *turnObserver
	metrics     *metrics.Registry
	requests    *accesslog.Observer
	holds       []*commitHold
}

func newTurnProcess(t *testing.T, database *store.Store, application string, connections int32) *turnProcess {
	t.Helper()
	observer := &turnObserver{byPID: map[uint32]*turnCall{}}
	pooled := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = connections, 0, 0
		config.ConnConfig.RuntimeParams["application_name"] = application
		config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, observer)
	})
	handler, _, deps := newTestServer(t, testServerOptions{store: pooled, settle: time.Hour, documentTestHooks: true})
	documents, ok := deps.Docs.(*docs.Service)
	if !ok {
		t.Fatalf("the server's documents are a %T, want a *docs.Service", deps.Docs)
	}
	registry := metrics.New()
	return &turnProcess{
		application: application, handler: handler, documents: documents,
		store: pooled, seen: database, observer: observer,
		metrics: registry, requests: accesslog.NewObserver(registry, []string{http.MethodPost}),
	}
}

func (p *turnProcess) send(t *testing.T, request turnRequest) *turnCall {
	t.Helper()
	return p.start(t, &turnCall{turnRequest: request})
}

func (p *turnProcess) sendAll(t *testing.T, requests []turnRequest) []*turnCall {
	t.Helper()
	calls := make([]*turnCall, len(requests))
	for index, request := range requests {
		calls[index] = p.send(t, request)
	}
	return calls
}

// sendHeld sends request and waits until it stands at its commit. The test's end lets it go, before
// it waits for any call of the process.
func (p *turnProcess) sendHeld(t *testing.T, request turnRequest) *turnCall {
	t.Helper()
	hold := &commitHold{reached: make(chan struct{}), let: make(chan struct{})}
	p.holds = append(p.holds, hold)
	call := p.start(t, &turnCall{turnRequest: request, holds: hold})
	select {
	case <-hold.reached:
	case <-call.done:
		t.Fatalf("%s answered before its commit: %s", call.name, call.answer())
	case <-testwait.Context(t).Done():
		t.Fatalf("%s neither reached its commit nor answered", call.name)
	}
	return call
}

func (p *turnProcess) start(t *testing.T, call *turnCall) *turnCall {
	t.Helper()
	call.response, call.done = httptest.NewRecorder(), make(chan struct{})
	call.conns = map[uint32]*turnTransaction{}
	request := newDispatchRequest(t, call.method, call.target, call.body, cmp.Or(call.login, "alice"))
	if call.key != "" {
		request.Header.Set("Idempotency-Key", call.key)
	}
	request = request.WithContext(accesslog.WithObserver(context.WithValue(request.Context(), turnCallKey{}, call), p.requests))
	go func() {
		defer close(call.done)
		p.handler.ServeHTTP(call.response, request)
	}()
	testcleanup.Add(t, func() {
		for _, hold := range p.holds {
			hold.release()
		}
		testwait.ReceiveInCleanup(t, call.name+" to return", call.done)
	})
	return call
}

func (c *turnCall) answered() bool {
	select {
	case <-c.done:
		return true
	default:
		return false
	}
}

func (c *turnCall) answer() string {
	return fmt.Sprintf("%d %s", c.response.Code, strings.TrimSpace(c.response.Body.String()))
}

// turnCount says where a set of requests stand.
type turnCount struct {
	// Answered have returned.
	Answered int
	// AtLock hold a connection and wait at a lock in Postgres.
	AtLock int
	// ForConnection wait for a connection of the pool, all of which are in use.
	ForConnection int
	// InMemory found a lock busy, gave their connection back, and hold none.
	InMemory int
	// Running are at none of these places yet.
	Running []string
}

func (n turnCount) String() string {
	return fmt.Sprintf("%d wait at a lock with a connection, %d wait for a connection, %d wait in memory with none, %d answered, %d still run %v",
		n.AtLock, n.ForConnection, n.InMemory, n.Answered, len(n.Running), n.Running)
}

func (p *turnProcess) count(t *testing.T, calls []*turnCall) turnCount {
	t.Helper()
	rows, err := p.seen.Pool.Query(testwait.ReadingContext(t), `
		select pid::bigint from pg_stat_activity
		where datname = current_database() and wait_event_type = 'Lock'`)
	if err != nil {
		t.Fatalf("read who waits at a lock: %v", err)
	}
	waiting, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatalf("read who waits at a lock: %v", err)
	}
	p.observer.mu.Lock()
	defer p.observer.mu.Unlock()
	var count turnCount
	pool := p.store.Pool.Stat()
	exhausted := pool.AcquiredConns() == pool.MaxConns()
	for _, call := range calls {
		atLock := false
		for pid := range call.conns {
			atLock = atLock || slices.Contains(waiting, int64(pid))
		}
		switch {
		case call.answered():
			count.Answered++
		case atLock:
			count.AtLock++
		case call.gaveBack:
			count.InMemory++
		case call.acquiring > 0 && exhausted:
			count.ForConnection++
		default:
			count.Running = append(count.Running, call.name)
		}
	}
	return count
}

// awaitPlaces waits until each of calls has answered or waits in one of the three ways.
func (p *turnProcess) awaitPlaces(t *testing.T, what string, calls ...*turnCall) turnCount {
	t.Helper()
	return testwait.Until(t, what, func() (turnCount, bool) {
		count := p.count(t, calls)
		return count, len(count.Running) == 0
	})
}

// requireAnswered waits for call to succeed, and names who waits for whom where it does not.
func (p *turnProcess) requireAnswered(t *testing.T, call *turnCall, when string) {
	t.Helper()
	testwait.Until(t, call.name+" to answer "+when, func() (string, bool) {
		if call.answered() {
			return "", true
		}
		return fmt.Sprintf("%s\n%s", p.count(t, []*turnCall{call}), whoWaitsForWhom(t, p.seen)), false
	})
	requireTurnsSucceed(t, call)
}

func requireTurnsSucceed(t *testing.T, calls ...*turnCall) {
	t.Helper()
	for _, call := range calls {
		testwait.Receive(t, call.name+" to answer once the lock is free", call.done)
		if call.response.Code < 200 || call.response.Code > 299 {
			t.Errorf("%s was refused once the lock was free: %s", call.name, call.answer())
		}
	}
}

func turnComment(issue, name string) turnRequest {
	return turnRequest{
		name: name, method: http.MethodPost, target: "/api/v1/issues/" + issue + "/comments",
		body: map[string]any{"body": name},
	}
}

func turnDocumentComment(artifactID, name string) turnRequest {
	return turnRequest{
		name: name, method: http.MethodPost, target: "/api/v1/artifacts/" + artifactID + "/comments",
		body: map[string]any{"body": name},
	}
}

func turnAsk(issue, name string) turnRequest {
	return turnRequest{
		name: name, method: http.MethodPost, target: "/api/v1/issues/" + issue + "/asks",
		body: map[string]any{"question": name},
	}
}

func turnMessage(issue, name string) turnRequest {
	return turnRequest{
		name: name, method: http.MethodPost, target: "/api/v1/issues/" + issue + "/messages",
		body: map[string]any{"body": name},
	}
}

func turnReview(artifactID, name string) turnRequest {
	return turnRequest{
		name: name, method: http.MethodPost, target: "/api/v1/artifacts/" + artifactID + "/reviews",
		body: map[string]any{"state": "changes_requested", "reason": name},
	}
}

func turnRequests(count int, request func(index int) turnRequest) []turnRequest {
	requests := make([]turnRequest, count)
	for index := range requests {
		requests[index] = request(index)
	}
	return requests
}
