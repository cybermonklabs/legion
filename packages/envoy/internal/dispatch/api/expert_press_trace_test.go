package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestExpertPressRouteTrace reports a small-fixture baseline. It is not a production
// latency check. Compare statement shapes, counts and response bytes on the same case.
func TestExpertPressRouteTrace(t *testing.T) {
	listener, sends := newBroadcastListener(t, agentSessions)
	database := storetest.Open(t)
	tracer := expertPressTracer{}
	// The server fixture opens its traced pool after it receives its identity. Put the
	// cookie's session lookups on a traced pool on the same database too.
	sessions := store.NewPgSessionStore(storetest.Traced(t, database.Pool, tracer, nil))
	generation, err := sessions.EnsureSession(t.Context(), signedInLogin)
	if err != nil {
		t.Fatalf("establish cookie session: %v", err)
	}
	seedPeople(t, database, signedInLogin)
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(signedInLogin, generation, testSigningKey, true))
	if err != nil {
		t.Fatalf("parse session cookie: %v", err)
	}
	handler, _, _ := newTestServer(t, testServerOptions{
		store:    database,
		tracer:   tracer,
		identity: identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions},
		envoyURL: listener.URL,
		settle:   time.Hour,
	})
	// Reuse the issue and comment setup requests, but authenticate them with the same
	// real cookie as the measured browser requests.
	setup := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Del("X-Dispatch-User")
		r.AddCookie(cookie)
		handler.ServeHTTP(w, r)
	})
	commentBody := unshownText("A **stored** comment for the expert press trace.")
	issueKey := commentingIssue(t, setup, "PRESS", commentBody)
	askID := openAskAs(t, handler, issueKey, "s1", "Proceed with the **sample**?")

	// No GET has filled the list cache. The seed write does not fill the process tree
	// cache, but it stores the tree in Postgres. Remove that row for a cold tree read too.
	sum := pmdoc.TextSum(commentBody)
	if _, err := database.Pool.Exec(t.Context(), `delete from text_trees where sum = $1`, sum[:]); err != nil {
		t.Fatalf("forget the comment's stored tree: %v", err)
	}

	askPath := "/api/v1/asks/" + askID
	commentsPath := "/api/v1/issues/" + issueKey + "/comments"
	for _, tc := range []struct {
		name, method, path string
		body               any
		status             int
		bearer             bool
		treePath           string
		observeListener    bool
	}{
		{name: "cookie-get-ask", method: http.MethodGet, path: askPath, status: http.StatusOK, treePath: "ask.question_tree"},
		{name: "bearer-get-ask", method: http.MethodGet, path: askPath, status: http.StatusOK, bearer: true, treePath: "ask.question_tree"},
		{name: "cookie-post-answer", method: http.MethodPost, path: askPath + "/answer", status: http.StatusOK,
			body: map[string]any{"selected": []string{"Yes"}, "text": "Proceed with the sample."}},
		{name: "cookie-get-comments-cold", method: http.MethodGet, path: commentsPath, status: http.StatusOK, treePath: "0.body_tree"},
		{name: "cookie-post-comment", method: http.MethodPost, path: commentsPath, status: http.StatusCreated,
			body: map[string]string{"body": "A **new** comment for the expert press trace."}},
		{name: "cookie-keyed-send", method: http.MethodPost, path: "/api/v1/agents/s1/messages", status: http.StatusCreated,
			body: map[string]string{"body": "Please check the sample.", "delivery": "steer"}, observeListener: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := newDispatchRequest(t, tc.method, tc.path, tc.body, "")
			if tc.bearer {
				request.Header.Set("Authorization", "Bearer agent-token")
			} else {
				request.AddCookie(cookie)
				request.Header.Set(displayTreesHeader, "1")
				if tc.method == http.MethodPost {
					request.Header.Set(contracts.DispatchLoginHeader, signedInLogin)
					request.Header.Set(contracts.IdempotencyKeyHeader, "press-trace-"+tc.name)
				}
			}

			trace := &expertPressRequestTrace{}
			ctx := context.WithValue(request.Context(), expertPressTraceKey{}, trace)
			if tc.observeListener {
				ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
					GetConn: trace.listenerRequestStarted, GotFirstResponseByte: trace.listenerFirstByte,
				})
			}
			request = request.WithContext(ctx)
			response := httptest.NewRecorder()
			started := time.Now()
			handler.ServeHTTP(response, request)
			elapsed := time.Since(started)
			trace.log(t, request, response, started, elapsed)

			if response.Code != tc.status {
				t.Fatalf("status=%d, want %d: %s", response.Code, tc.status, response.Body.String())
			}
			if tc.treePath != "" {
				wantTrees := !tc.bearer
				if _, present := valueAt(t, response, tc.treePath); present != wantTrees {
					t.Errorf("%s present=%v, want %v", tc.treePath, present, wantTrees)
				}
			}
			if tc.observeListener {
				message := decodeBody[model.Message](t, response)
				if len(message.Deliveries) != 1 || message.Deliveries[0].State != "sent" {
					t.Fatalf("deliveries=%#v, want one sent attempt", message.Deliveries)
				}
				if got := sends.targets(); !equalStrings(got, []string{"s1"}) {
					t.Errorf("fake listener sends=%v, want [s1]", got)
				}
			}
		})
	}
}

type expertPressTraceKey struct{}

type expertPressSpanKind string

const (
	expertPressQuery   expertPressSpanKind = "db_query"
	expertPressBatch   expertPressSpanKind = "db_batch"
	expertPressAcquire expertPressSpanKind = "db_pool_acquire"
)

type expertPressEvent struct {
	kind    expertPressSpanKind
	sql     string
	start   time.Time
	elapsed time.Duration
	failed  bool
}

type expertPressRequestTrace struct {
	statementCounter
	mu           sync.Mutex
	events       []expertPressEvent
	listenerFrom time.Time
}

// The tracer shares no state between requests or pools. The marker selects the six
// requests. The access-log timing marker excludes work detached via detachedFrom,
// even when a background write starts before ServeHTTP returns.
type expertPressTracer struct{}

func expertPressTraceOf(ctx context.Context) *expertPressRequestTrace {
	trace, _ := ctx.Value(expertPressTraceKey{}).(*expertPressRequestTrace)
	if trace == nil || accesslog.TimingOf(ctx) == nil {
		return nil
	}
	return trace
}

type expertPressSpan struct {
	trace *expertPressRequestTrace
	start time.Time
	sql   string
}

func (expertPressTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if trace := expertPressTraceOf(ctx); trace != nil {
		span := expertPressSpan{trace: trace, start: time.Now(), sql: data.SQL}
		ctx = trace.statementCounter.TraceQueryStart(ctx, conn, data)
		return context.WithValue(ctx, expertPressQuery, span)
	}
	return ctx
}

func (expertPressTracer) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	if span, ok := ctx.Value(expertPressQuery).(expertPressSpan); ok {
		span.trace.statementCounter.TraceQueryEnd(ctx, conn, data)
		span.record(expertPressQuery, span.sql, data.Err)
	}
}

func (expertPressTracer) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if trace := expertPressTraceOf(ctx); trace != nil {
		span := expertPressSpan{trace: trace, start: time.Now()}
		ctx = trace.statementCounter.TraceBatchStart(ctx, conn, data)
		return context.WithValue(ctx, expertPressBatch, span)
	}
	return ctx
}

func (expertPressTracer) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	if span, ok := ctx.Value(expertPressBatch).(expertPressSpan); ok {
		span.trace.statementCounter.TraceBatchQuery(ctx, conn, data)
		// pgx consumes the results in order. This is cumulative from batch start,
		// including any earlier results and client work, not a server time per query.
		span.record("db_batch_statement_cumulative", data.SQL, data.Err)
	}
}

func (expertPressTracer) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	if span, ok := ctx.Value(expertPressBatch).(expertPressSpan); ok {
		span.trace.statementCounter.TraceBatchEnd(ctx, conn, data)
		span.record(expertPressBatch, "", data.Err)
	}
}

func (expertPressTracer) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	if trace := expertPressTraceOf(ctx); trace != nil {
		return context.WithValue(ctx, expertPressAcquire, expertPressSpan{trace: trace, start: time.Now()})
	}
	return ctx
}

func (expertPressTracer) TraceAcquireEnd(ctx context.Context, _ *pgxpool.Pool, data pgxpool.TraceAcquireEndData) {
	if span, ok := ctx.Value(expertPressAcquire).(expertPressSpan); ok {
		span.record(expertPressAcquire, "", data.Err)
	}
}

func (span expertPressSpan) record(kind expertPressSpanKind, sql string, err error) {
	elapsed := time.Since(span.start)
	span.trace.mu.Lock()
	defer span.trace.mu.Unlock()
	span.trace.events = append(span.trace.events, expertPressEvent{kind, sql, span.start, elapsed, err != nil})
}

// The direct Send's listener calls are sequential. These hooks measure the real
// client's time to first byte, including connection acquisition, against a local
// fake. They measure neither fake service alone nor a production delivery receipt.
func (trace *expertPressRequestTrace) listenerRequestStarted(_ string) {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	trace.listenerFrom = time.Now()
}

func (trace *expertPressRequestTrace) listenerFirstByte() {
	now := time.Now()
	trace.mu.Lock()
	defer trace.mu.Unlock()
	if start := trace.listenerFrom; !start.IsZero() {
		trace.events = append(trace.events, expertPressEvent{
			kind: "fake_listener_client_to_first_byte", start: start, elapsed: now.Sub(start),
		})
		trace.listenerFrom = time.Time{}
	}
}

func (trace *expertPressRequestTrace) log(t *testing.T, request *http.Request, response *httptest.ResponseRecorder, started time.Time, elapsed time.Duration) {
	t.Helper()
	trace.mu.Lock()
	defer trace.mu.Unlock()
	var dbElapsed, acquireElapsed time.Duration
	for _, event := range trace.events {
		switch event.kind {
		case expertPressQuery, expertPressBatch:
			dbElapsed += event.elapsed
		case expertPressAcquire:
			acquireElapsed += event.elapsed
		}
	}
	// These are sums of client-side spans, which can overlap. Count a batch's span
	// once in the sum. Query spans include consumption of rows, not just server work.
	t.Logf("%s %s status=%d bytes=%d handler_elapsed=%s statements=%d db_client_elapsed_sum=%s db_pool_acquire_elapsed_sum=%s",
		request.Method, request.URL.Path, response.Code, response.Body.Len(), elapsed, trace.mark(), dbElapsed, acquireElapsed)
	for _, event := range trace.events {
		if event.sql != "" {
			t.Logf("%s offset=%s elapsed=%s failed=%t sql=%q", event.kind, event.start.Sub(started), event.elapsed, event.failed,
				strings.Join(strings.Fields(event.sql), " "))
		} else {
			t.Logf("%s offset=%s elapsed=%s failed=%t", event.kind, event.start.Sub(started), event.elapsed, event.failed)
		}
	}
	t.Logf("response_body=%q", response.Body.String())
}
