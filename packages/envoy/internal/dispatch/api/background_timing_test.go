package api

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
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

// A broadcast's delivery is work the request hands to the server's background (detachedFrom),
// and none of its statements adds to the request's line. The listener holds every send until the
// request's line is written, so the delivery records each recipient's outcome after the line,
// on the context the request handed it; that context carries no request's timing, so the line's
// db_ms, db_calls and db_wait_ms never count it, whether the work runs before the line is written
// or after.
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
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL, tracer: carriers})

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
	served.detached.wait()
	carriers.lineWritten.Store(false)

	select {
	case <-reached:
	default:
		t.Fatal("the broadcast's delivery never reached the listener, so nothing was measured")
	}
	if carriers.after.Load() == 0 {
		t.Fatal("no statement ran after the request's line was written, so nothing was measured")
	}
	if carried := carriers.carriedStatements(); len(carried) > 0 {
		t.Fatalf("the broadcast's delivery ran %d statements after its request's line was written on a context that still carries that line's timing (db_ms, db_calls, db_wait_ms), want none:\n%s",
			len(carried), strings.Join(carried, "\n"))
	}
	created := decodeBody[broadcastResponse](t, response)
	for _, recipient := range awaitBroadcastDeliveries(t, handler, created.ID).Recipients {
		if attempt := recipient.Message.Deliveries[0]; attempt.State != "sent" {
			t.Fatalf("%s attempt = %#v, want sent: the delivery did not finish", recipient.SessionID, attempt)
		}
	}
}
