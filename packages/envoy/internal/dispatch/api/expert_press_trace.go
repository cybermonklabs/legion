package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	expertPressSendName     = "cookie-keyed-send"
	expertPressCommentsTree = "0.body_tree"
	expertPressNewComment   = "A **new** comment for the expert press trace."
	expertPressSendBody     = "Please check the sample."
)

type expertPressCase struct {
	name, method, path string
	body               any
	status             int
	bearer             bool
	treePath           string
	// withoutTrees omits Dispatch-Trees for cookie requests. importFirst forces the Inbox
	// read to import the exported snapshot on a second connection (inbox.WithImportFirst).
	withoutTrees, importFirst bool
}

func expertPressCases(issueKey, askID, option string) (reads, writes []expertPressCase) {
	askPath := "/api/v1/asks/" + askID
	commentsPath := "/api/v1/issues/" + issueKey + "/comments"
	answer := map[string]any{"text": "Proceed with the sample.", "expected_edited_at": nil}
	if option != "" {
		answer["selected"] = []string{option}
	}
	reads = []expertPressCase{
		{name: "cookie-get-ask", method: http.MethodGet, path: askPath, status: http.StatusOK, treePath: "ask.question_tree"},
		{name: "bearer-get-ask", method: http.MethodGet, path: askPath, status: http.StatusOK, bearer: true, treePath: "ask.question_tree"},
		{name: "cookie-get-comments", method: http.MethodGet, path: commentsPath, status: http.StatusOK, treePath: expertPressCommentsTree},
	}
	writes = []expertPressCase{
		{name: "cookie-post-answer", method: http.MethodPost, path: askPath + "/answer", status: http.StatusOK, body: answer},
		{name: "cookie-post-comment", method: http.MethodPost, path: commentsPath, status: http.StatusCreated,
			body: map[string]string{"body": expertPressNewComment}},
	}
	return reads, writes
}

type expertPressTraceKey struct{}

type expertPressSpanKind string

const (
	expertPressQuery             expertPressSpanKind = "db_query"
	expertPressBatch             expertPressSpanKind = "db_batch"
	expertPressAcquire           expertPressSpanKind = "db_pool_acquire"
	expertPressListenerFirstByte expertPressSpanKind = "fake_listener_client_to_first_byte"
)

type expertPressEvent struct {
	kind    expertPressSpanKind
	sql     string
	start   time.Time
	elapsed time.Duration
	pid     uint32
	failed  bool
}

type expertPressRequestTrace struct {
	statementCounter
	mu           sync.Mutex
	events       []expertPressEvent
	listenerFrom time.Time
	listenerName string
}

// The tracer shares no state between requests or pools. The marker selects the measured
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
		span.record(expertPressQuery, span.sql, conn, data.Err)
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
		span.record("db_batch_statement_cumulative", data.SQL, conn, data.Err)
	}
}

func (expertPressTracer) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	if span, ok := ctx.Value(expertPressBatch).(expertPressSpan); ok {
		span.trace.statementCounter.TraceBatchEnd(ctx, conn, data)
		span.record(expertPressBatch, "", conn, data.Err)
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
		span.record(expertPressAcquire, "", data.Conn, data.Err)
	}
}

func (span expertPressSpan) record(kind expertPressSpanKind, sql string, conn *pgx.Conn, err error) {
	elapsed := time.Since(span.start)
	var pid uint32
	if conn != nil {
		pid = conn.PgConn().PID()
	}
	span.trace.mu.Lock()
	defer span.trace.mu.Unlock()
	span.trace.events = append(span.trace.events, expertPressEvent{
		kind: kind, sql: sql, start: span.start, elapsed: elapsed, pid: pid, failed: err != nil,
	})
}

// The direct Send's listener calls are sequential. These hooks measure the real
// client's time to first byte, including connection acquisition, against a local
// fake. They measure neither fake service alone nor a production delivery receipt.
func (trace *expertPressRequestTrace) listenerRequestStarted(_ string) {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	trace.listenerFrom = time.Now()
	trace.listenerName = ""
}

// The fixture receives each request after GetConn and before the first byte. The
// intercept only names the call; the existing fake serves it.
func (trace *expertPressRequestTrace) listenerRequestReceived(_ http.ResponseWriter, r *http.Request) bool {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	if !trace.listenerFrom.IsZero() {
		trace.listenerName = r.Method + " " + r.URL.Path
	}
	return false
}

func (trace *expertPressRequestTrace) listenerFirstByte() {
	now := time.Now()
	trace.mu.Lock()
	defer trace.mu.Unlock()
	if start := trace.listenerFrom; !start.IsZero() {
		trace.events = append(trace.events, expertPressEvent{
			kind: expertPressListenerFirstByte, sql: trace.listenerName, start: start, elapsed: now.Sub(start),
		})
		trace.listenerFrom = time.Time{}
	}
}

// roundTrips is how many round trips the request's statements took: one for each query the
// tracer saw end, begin and commit among them, and one for each batch, whatever the batch held.
func (trace *expertPressRequestTrace) roundTrips() int {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	trips := 0
	for _, event := range trace.events {
		if event.kind == expertPressQuery || event.kind == expertPressBatch {
			trips++
		}
	}
	return trips
}

func (trace *expertPressRequestTrace) log(logf func(string, ...any), request *http.Request, response *httptest.ResponseRecorder, started time.Time, elapsed time.Duration, statements, roundTrips int, observeListener bool) {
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
	logf("%s %s status=%d bytes=%d sha256=%x handler_started_utc=%s handler_elapsed=%s statements=%d round_trips=%d db_client_elapsed_sum=%s db_pool_acquire_elapsed_sum=%s",
		request.Method, request.URL.Path, response.Code, response.Body.Len(), sha256.Sum256(response.Body.Bytes()),
		started.UTC().Format(time.RFC3339Nano), elapsed, statements, roundTrips, dbElapsed, acquireElapsed)
	for _, event := range trace.events {
		offset := event.start.Sub(started)
		switch {
		case event.kind == expertPressListenerFirstByte:
			logf("%s offset=%s elapsed=%s request=%q", event.kind, offset, event.elapsed, event.sql)
		case event.sql != "":
			logf("%s offset=%s elapsed=%s failed=%t backend_pid=%d sql=%q", event.kind, offset, event.elapsed, event.failed,
				event.pid, strings.Join(strings.Fields(event.sql), " "))
		default:
			logf("%s offset=%s elapsed=%s failed=%t backend_pid=%d", event.kind, offset, event.elapsed, event.failed, event.pid)
		}
	}
	if observeListener {
		trace.logFirstAttempt(logf, started)
	}
}

// Bound the first attempt on the baseline path from the pending route lookup to
// completion of the settlement COMMIT on the UPDATE's connection. This includes
// both listener calls, Dispatch work and database waits, not receipt by an agent.
// A path with different SQL markers should not manufacture the same measurement.
func (trace *expertPressRequestTrace) logFirstAttempt(logf func(string, ...any), started time.Time) {
	var from time.Time
	var settlePID uint32
	var sawSend bool
	for _, event := range trace.events {
		if event.failed {
			continue
		}
		if event.kind == expertPressListenerFirstByte && event.sql == "POST /v1/messages/send" {
			sawSend = true
		}
		if event.kind != expertPressQuery {
			continue
		}
		switch sql := strings.TrimSpace(event.sql); {
		case from.IsZero() && strings.HasPrefix(sql, "select session_id from message_deliveries"):
			from = event.start
		case sawSend && strings.HasPrefix(sql, "update message_deliveries set envelope_id"):
			settlePID = event.pid
		case !from.IsZero() && settlePID != 0 && event.pid == settlePID && sql == "commit":
			logf("first_attempt_client_bounds offset=%s elapsed=%s start=pending_route_lookup_start end=settle_commit_end settle_backend_pid=%d",
				from.Sub(started), event.start.Add(event.elapsed).Sub(from), settlePID)
			return
		}
	}
	logf("first_attempt_client_bounds unavailable: pending route lookup, fake send POST or settlement commit marker not found")
}

const expertPressOperatorLogin = "alice@d.example"

type expertPressMeasurement struct {
	handler   http.Handler
	cookie    *http.Cookie
	sendTrace expertPressRequestTrace
	mu        sync.Mutex
	targets   []string
}

func expertPressPool(ctx context.Context, pool *store.Pool) (*store.Pool, error) {
	return tracedCorpusPool(ctx, pool, expertPressTracer{})
}

func tracedCorpusPool(ctx context.Context, pool *store.Pool, tracer pgx.QueryTracer) (*store.Pool, error) {
	config := pool.Config()
	config.ConnConfig.Tracer = tracer
	opened, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, err
	}
	return store.NewPool(opened), nil
}

// startListener serves the seeded session on loopback and records each Send handled there.
func (rig *expertPressMeasurement) startListener(sessionID string) *httptest.Server {
	type session struct {
		ID           string   `json:"session_id"`
		Title        string   `json:"title"`
		Capabilities []string `json:"capabilities"`
	}
	seed := session{ID: sessionID, Title: "seeded expert trace subject", Capabilities: []string{"aside", "btw", "steer"}}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rig.sendTrace.listenerRequestReceived(w, r)
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/"+sessionID:
			_ = json.NewEncoder(w).Encode(struct {
				session
				State    string `json:"state"`
				LastSeen int64  `json:"last_seen"`
			}{seed, envoy.StateLive, time.Now().UnixMilli()})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_ = json.NewEncoder(w).Encode([1]session{seed})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var request struct {
				TargetSession string `json:"target_session"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				http.Error(w, "invalid Send request", http.StatusBadRequest)
				return
			}
			rig.mu.Lock()
			rig.targets = append(rig.targets, request.TargetSession)
			rig.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]string{
				"event_id": "envelope-" + request.TargetSession, "recipient": request.TargetSession,
			})
		default:
			http.NotFound(w, r)
		}
	}))
}

func (rig *expertPressMeasurement) request(ctx context.Context, logf func(string, ...any), tc expertPressCase, responseDir string) (*httptest.ResponseRecorder, error) {
	var body []byte
	if tc.body != nil {
		encoded, err := json.Marshal(tc.body)
		if err != nil {
			return nil, fmt.Errorf("encode request: %w", err)
		}
		body = encoded
	}
	request := httptest.NewRequest(tc.method, tc.path, bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	if tc.bearer {
		request.Header.Set("Authorization", "Bearer agent-token")
	} else {
		request.AddCookie(rig.cookie)
		if !tc.withoutTrees {
			request.Header.Set(displayTreesHeader, "1")
		}
		if tc.method == http.MethodPost {
			request.Header.Set(contracts.DispatchLoginHeader, expertPressOperatorLogin)
			request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
		}
	}
	if tc.importFirst {
		ctx = inbox.WithImportFirst(ctx)
	}
	trace := &expertPressRequestTrace{}
	observeListener := tc.name == expertPressSendName
	if observeListener {
		trace = &rig.sendTrace
		ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
			GetConn: trace.listenerRequestStarted, GotFirstResponseByte: trace.listenerFirstByte,
		})
	}
	request = request.WithContext(context.WithValue(ctx, expertPressTraceKey{}, trace))
	response := httptest.NewRecorder()
	logf("case=%s", tc.name)
	started := time.Now()
	rig.handler.ServeHTTP(response, request)
	elapsed := time.Since(started)
	trace.log(logf, request, response, started, elapsed, trace.statementCounter.mark(), trace.roundTrips(), observeListener)

	body = response.Body.Bytes()
	if responseDir != "" {
		path := filepath.Join(responseDir, tc.name+".json")
		if err := os.WriteFile(path, body, 0o600); err != nil {
			return nil, fmt.Errorf("save response bytes: %w", err)
		}
		logf("raw_response=%s", path)
	}
	if response.Code != tc.status {
		snippet := body[:min(512, len(body))]
		return nil, fmt.Errorf("status=%d, want %d; first %d response bytes: %q", response.Code, tc.status, len(snippet), snippet)
	}
	return response, nil
}

func (rig *expertPressMeasurement) send(ctx context.Context, logf func(string, ...any), database *store.Store, sessionID, responseDir string) error {
	response, err := rig.request(ctx, logf, expertPressCase{
		name: expertPressSendName, method: http.MethodPost, path: "/api/v1/agents/" + sessionID + "/messages",
		status: http.StatusCreated, body: map[string]string{"body": expertPressSendBody, "delivery": "steer"},
	}, responseDir)
	if err != nil {
		return err
	}
	var message model.Message
	if err := json.Unmarshal(response.Body.Bytes(), &message); err != nil {
		return fmt.Errorf("decode Send response: %w", err)
	}
	if len(message.Deliveries) != 1 {
		return fmt.Errorf("response attempts=%d, want 1", len(message.Deliveries))
	}
	attempt := message.Deliveries[0]
	if attempt.Attempt != 1 || attempt.SessionID != sessionID || attempt.State != "sent" {
		return fmt.Errorf("response attempt=%d session=%q state=%q, want 1 %q sent", attempt.Attempt, attempt.SessionID, attempt.State, sessionID)
	}
	rig.mu.Lock()
	if len(rig.targets) != 1 || rig.targets[0] != sessionID {
		err := fmt.Errorf("fake listener sends=%v, want [%s]", rig.targets, sessionID)
		rig.mu.Unlock()
		return err
	}
	rig.mu.Unlock()
	var attempts, sent int
	if err := database.Pool.QueryRow(ctx, `
		select count(*), count(*) filter (
			where attempt = 1 and state = 'sent' and session_id = $2 and envelope_id = $3)
		from message_deliveries where message_id = $1
	`, message.ID, sessionID, "envelope-"+sessionID).Scan(&attempts, &sent); err != nil {
		return fmt.Errorf("read stored Send attempts: %w", err)
	}
	if attempts != 1 || sent != 1 {
		return fmt.Errorf("stored Send attempts=%d sent_to_fake=%d, want 1 and 1", attempts, sent)
	}
	logf("attempt=1 state=sent target=%s fake_send_posts=1", sessionID)
	return nil
}
