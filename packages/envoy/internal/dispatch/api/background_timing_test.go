package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// lineCarriers is a pool tracer that, once its request's line has been written (lineWritten), keeps
// each statement and batch whose context still carries a request's access-log timing
// (accesslog.TimingOf): work handed to the background that would add to a request's db_ms,
// db_calls and db_wait_ms. It counts every statement it sees after the line too, so a test knows
// the background work ran.
type lineCarriers struct {
	lineWritten atomic.Bool
	after       atomic.Int64
	mu          sync.Mutex
	carried     []string
}

func (l *lineCarriers) seen(ctx context.Context, sql string) {
	if !l.lineWritten.Load() {
		return
	}
	l.after.Add(1)
	if accesslog.TimingOf(ctx) == nil {
		return
	}
	first, _, _ := strings.Cut(strings.TrimSpace(sql), "\n")
	l.mu.Lock()
	l.carried = append(l.carried, first)
	l.mu.Unlock()
}

func (l *lineCarriers) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	l.seen(ctx, data.SQL)
	return ctx
}

func (l *lineCarriers) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (l *lineCarriers) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	sql := "a batch"
	if data.Batch != nil && data.Batch.Len() > 0 {
		sql = "a batch starting " + data.Batch.QueuedQueries[0].SQL
	}
	l.seen(ctx, sql)
	return ctx
}

func (l *lineCarriers) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (l *lineCarriers) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (l *lineCarriers) carriedStatements() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.carried...)
}

// A request context must be detected and a detached context must not: the timing test below uses
// this tracer to decide whether delivery work still carries the request's access-log timing.
func TestLineCarriersDistinguishesRequestTimingFromDetachedWork(t *testing.T) {
	t.Parallel()
	var carriers lineCarriers
	handler := accesslog.Handler("/control", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		carriers.TraceQueryStart(r.Context(), nil, pgx.TraceQueryStartData{SQL: "select before_line"})
		carriers.lineWritten.Store(true)
		carriers.TraceQueryStart(r.Context(), nil, pgx.TraceQueryStartData{SQL: "select carrying_timing"})
		carriers.TraceQueryStart(accesslog.Detached(r.Context()), nil, pgx.TraceQueryStartData{SQL: "select detached"})
	}), nil)
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/control", nil))
	if got := carriers.carriedStatements(); len(got) != 1 || got[0] != "select carrying_timing" {
		t.Fatalf("the statements carrying request timing are %q, want only the request-context statement", got)
	}
	if got := carriers.after.Load(); got != 2 {
		t.Fatalf("the tracer counted %d statements after the line, want two", got)
	}
}

// A broadcast's copies are work no part of which runs behind its request: this build's create
// commits each copy's delivery intent and sends nothing itself, and the relay beside the server
// sends them, on its own goroutine and its own context (dispatch://INFRA-7343). The listener
// holds every send until the request's line is written, so each send is made after the line, and
// that line's db_ms, db_calls and db_wait_ms count none of its statements.
func TestABroadcastsDeliveryAddsNothingToItsRequestsLine(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	reached := make(chan struct{}, 8)
	listener, _ := newBroadcastListener(t, broadcastSessions, func(_ http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send" {
			reached <- struct{}{}
			<-release
		}
		return false
	})
	carriers := &lineCarriers{}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL, tracer: carriers, relay: true})
	// The observer's queries must not be counted as delivery work in carriers.
	observer := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = nil
	})

	response := postBroadcast(t, handler, map[string]any{
		"body":        "Stand down and report status.",
		"delivery":    "steer",
		"session_ids": []string{"planner", "tester"},
	}, "alice")
	carriers.lineWritten.Store(true)
	if response.Code != http.StatusCreated {
		t.Fatalf("create broadcast: status=%d body=%s", response.Code, response.Body.String())
	}
	close(release)
	// The listener's arrival precedes the relay's settlement. Wait for each copy's intent to
	// settle before ending the measurement, using the untraced observer so the wait itself
	// cannot satisfy the check that background statements ran.
	testwait.Receive(t, "a copy of the broadcast to reach the listener", reached)
	created := decodeBody[broadcastResponse](t, response)
	if len(created.Recipients) != 2 {
		t.Fatalf("the broadcast has %d recipients, want two", len(created.Recipients))
	}
	var posts []string
	for _, recipient := range created.Recipients {
		posts = append(posts, recipient.Message.ID)
	}
	awaitIntentsSettled(t, observer, posts...)
	served.detached.Wait()
	carriers.lineWritten.Store(false)
	if carriers.after.Load() == 0 {
		t.Fatal("no statement ran after the request's line was written, so nothing was measured")
	}
	if carried := carriers.carriedStatements(); len(carried) > 0 {
		t.Fatalf("the broadcast's delivery ran %d statements after its request's line was written on a context that still carries that line's timing (db_ms, db_calls, db_wait_ms), want none:\n%s",
			len(carried), strings.Join(carried, "\n"))
	}

	for _, recipient := range awaitBroadcastDeliveries(t, handler, created.ID).Recipients {
		if attempt := recipient.Message.Deliveries[0]; attempt.State != "sent" {
			t.Fatalf("%s attempt = %#v, want sent: the delivery did not finish", recipient.SessionID, attempt)
		}
	}
}
