package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestExpertPressStatementCounts(t *testing.T) {
	t.Parallel()
	rig := newExpertPressRig(t, storetest.Open(t), agentSessions)
	issueKey, askID := seedSmallExpertPress(t, rig, unshownText(expertPressStoredComment))

	body := unshownText("A **second** top-level comment for the statement count.")
	response := sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/comments", map[string]any{
		"body":  body,
		"actor": map[string]string{"kind": "session", "id": expertPressSession},
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("create second comment: status=%d body=%s", response.Code, response.Body.String())
	}
	forgetExpertPressCommentTree(t, rig.database, body)
	replyToAskAs(t, rig.handler, issueKey, askID, expertPressSession, unshownText("I **checked** the sample."))
	replyToAskAs(t, rig.handler, issueKey, askID, "s2", unshownText("I **checked** it too."))

	const timeoutBookkeepingStatements = 3
	rig.wantStatements = map[string]int{
		"cookie-get-ask":             13 + timeoutBookkeepingStatements,
		"bearer-get-ask":             11 + timeoutBookkeepingStatements,
		expertPressColdComments:      6,
		expertPressKeptComments:      9,
		"cookie-post-answer":         36 + 4*timeoutBookkeepingStatements,
		"cookie-post-comment":        35 + 4*timeoutBookkeepingStatements,
		expertPressSendName:          26 + 2*timeoutBookkeepingStatements,
		expertPressBlockAnswer:       50 + 6*timeoutBookkeepingStatements,
		expertPressBlockAnswerChange: 56 + 6*timeoutBookkeepingStatements,
		expertPressAskReply:          37 + 4*timeoutBookkeepingStatements,
		meInboxCookieList:            10,
		meInboxCookieListNoTrees:     10,
		meInboxCookieCounts:          4,
		meInboxCookieCountsNoTrees:   4,
	}
	rig.wantRoundTrips = map[string]int{
		"cookie-get-ask":             11,
		"bearer-get-ask":             9,
		expertPressColdComments:      6,
		expertPressKeptComments:      9,
		"cookie-post-answer":         11,
		"cookie-post-comment":        10,
		expertPressSendName:          11,
		expertPressBlockAnswer:       16,
		expertPressBlockAnswerChange: 20,
		expertPressAskReply:          11,
		meInboxCookieList:            10,
		meInboxCookieListNoTrees:     10,
		meInboxCookieCounts:          4,
		meInboxCookieCountsNoTrees:   4,
	}
	reads, writes := smallExpertPressCases(issueKey, askID)
	for _, cases := range [][]expertPressCase{reads, writes} {
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) { rig.request(t, tc) })
		}
	}
	t.Run(expertPressSendName, func(t *testing.T) { rig.send(t, expertPressSession) })
	t.Run("me inbox", func(t *testing.T) {
		for _, tc := range []expertPressCase{
			{name: meInboxCookieList, method: http.MethodGet, path: "/api/v2/me/inbox", status: http.StatusOK, importFirst: true},
			{name: meInboxCookieListNoTrees, method: http.MethodGet, path: "/api/v2/me/inbox", status: http.StatusOK, importFirst: true, withoutTrees: true},
			{name: meInboxCookieCounts, method: http.MethodGet, path: "/api/v2/me/inbox?shape=counts", status: http.StatusOK},
			{name: meInboxCookieCountsNoTrees, method: http.MethodGet, path: "/api/v2/me/inbox?shape=counts", status: http.StatusOK, withoutTrees: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, trace := rig.traced(t, tc)
				if got := trace.statementKinds(func(sql string) bool { return sql == access.VisibleProjectsSQL }); len(got) != 1 {
					t.Errorf("standalone viewer gate queries = %d, want 1", len(got))
				}
			})
		}
	})
	rig.runPreparedWrites(t, issueKey, nil)
	response = sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/comments", map[string]any{
		"body":  unshownText("A **kept** list's new comment for the statement count."),
		"actor": map[string]string{"kind": "session", "id": expertPressSession},
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("create the kept list's new comment: status=%d body=%s", response.Code, response.Body.String())
	}
	t.Run(expertPressKeptComments, func(t *testing.T) { rig.readKeptComments(t, issueKey) })
}

const (
	meInboxCookieList          = "cookie-get-me-inbox"
	meInboxCookieListNoTrees   = "cookie-get-me-inbox-no-trees"
	meInboxCookieCounts        = "cookie-get-me-inbox-counts"
	meInboxCookieCountsNoTrees = "cookie-get-me-inbox-counts-no-trees"
)

func (rig *expertPressRig) readKeptComments(t *testing.T, issueKey string) *httptest.ResponseRecorder {
	t.Helper()
	awaitQuietDatabase(t, rig.database, false)
	return rig.request(t, expertPressCase{name: expertPressKeptComments, method: http.MethodGet,
		path: "/api/v1/issues/" + issueKey + "/comments", status: http.StatusOK})
}

const (
	expertPressSendName        = "cookie-keyed-send"
	expertPressCommentsTree    = "0.body_tree"
	expertPressColdComments    = "cookie-get-comments-cold"
	expertPressKeptComments    = "cookie-get-comments-kept"
	expertPressSession         = "s1"
	expertPressStoredComment   = "A **stored** comment for the expert press trace."
	expertPressBaselineComment = expertPressStoredComment + " (1)"
	expertPressNewComment      = "A **new** comment for the expert press trace."
	expertPressSendBody        = "Please check the sample."
)

type expertPressCase struct {
	name, method, path        string
	body                      any
	status                    int
	bearer                    bool
	treePath                  string
	withoutTrees, importFirst bool
}

func expertPressCases(issueKey, askID, option string) (reads, writes []expertPressCase) {
	askPath := "/api/v1/asks/" + askID
	commentsPath := "/api/v1/issues/" + issueKey + "/comments"
	answer := map[string]any{"text": "Proceed with the sample."}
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

func seedSmallExpertPress(t *testing.T, rig *expertPressRig, commentBody string) (issueKey, askID string) {
	t.Helper()
	issueKey = commentingIssue(t, rig.signedIn(), "PRESS", commentBody)
	askID = openAskAs(t, rig.handler, issueKey, expertPressSession, "Proceed with the **sample**?")

	forgetExpertPressCommentTree(t, rig.database, commentBody)
	return issueKey, askID
}

func forgetExpertPressCommentTree(t *testing.T, database *store.Store, body string) {
	t.Helper()
	awaitQuietDatabase(t, database, false)
	sum := pmdoc.TextSum(body)
	if _, err := database.Pool.Exec(t.Context(), `delete from text_trees where sum = $1`, sum[:]); err != nil {
		t.Fatalf("forget the comment's stored tree: %v", err)
	}
}

func smallExpertPressCases(issueKey, askID string) (reads, writes []expertPressCase) {
	reads, writes = expertPressCases(issueKey, askID, "Yes")
	for i := range reads {
		if reads[i].treePath == expertPressCommentsTree {
			reads[i].name = expertPressColdComments
		}
	}
	return reads, writes
}

const (
	expertPressBlockAnswer       = "cookie-post-block-answer"
	expertPressBlockAnswerChange = "cookie-post-block-answer-change"
	expertPressAskReply          = "cookie-post-ask-reply"
	expertPressBlockID           = "press-order"
	expertPressBlockQuestion     = "Should the sample ship before its review?"
	expertPressReplyBody         = "A **new** reply in the ask's thread for the expert press trace."
)

var expertPressPreparedWrites = []string{expertPressBlockAnswer, expertPressBlockAnswerChange, expertPressAskReply}

const expertPressBlockSpec = "Context for the question below.\n\n" +
	":::ask{#" + expertPressBlockID + " urgency=\"med\" multiple=\"false\"}\n" + expertPressBlockQuestion + "\n\n" +
	"- Ship: The sample ships first.\n- Hold: The review comes first.\n:::\n"

type expertPressTarget struct {
	issueKey, askID, artifactID string
}

func (rig *expertPressRig) runPreparedWrites(t *testing.T, issueKey string, check func(*testing.T, string, []byte, expertPressTarget)) {
	t.Helper()
	measure := func(tc expertPressCase, target expertPressTarget, roomLoaded bool) {
		t.Run(tc.name, func(t *testing.T) {
			awaitQuietDatabase(t, rig.database, false)
			if target.artifactID != "" {
				if loaded := slices.Contains(rig.documents.ResidentRooms(), target.artifactID); loaded != roomLoaded {
					t.Fatalf("the document service holds a room of %s: %t, want %t", target.artifactID, loaded, roomLoaded)
				}
			}
			got := rig.request(t, tc).Body.Bytes()
			if check != nil {
				check(t, tc.name, got, target)
			}
		})
	}

	block := rig.seedBlockAsk(t)
	answerPath := "/api/v1/asks/" + block.askID + "/answer"
	measure(expertPressCase{
		name: expertPressBlockAnswer, method: http.MethodPost, path: answerPath, status: http.StatusOK,
		body: map[string]any{"selected": []string{"Ship"}, "text": "Ship the sample first."},
	}, block, true)
	answer := readBlockAsk(t, rig.signedIn(), block.askID).Answer
	if answer == nil {
		t.Fatalf("ask %s reads no answer after %s", block.askID, expertPressBlockAnswer)
	}
	rig.settle(t, block.artifactID)
	if err := rig.documents.Evict(t.Context(), block.artifactID); err != nil {
		t.Fatalf("close the room of %s: %v", block.artifactID, err)
	}
	measure(expertPressCase{
		name: expertPressBlockAnswerChange, method: http.MethodPost, path: answerPath, status: http.StatusOK,
		body: map[string]any{"selected": []string{"Hold"}, "expected_answer_at": answer.At.UTC().Format(time.RFC3339Nano)},
	}, block, false)

	replied := expertPressTarget{issueKey: issueKey,
		askID: openAskAs(t, rig.handler, issueKey, expertPressSession, "Should the **reply** wait for the sample?")}
	replyToAskAs(t, rig.handler, issueKey, replied.askID, expertPressSession, "The sample is **ready**.")
	replyToAskAs(t, rig.handler, issueKey, replied.askID, "s2", "The review is **ready** too.")
	measure(expertPressCase{
		name: expertPressAskReply, method: http.MethodPost, path: "/api/v1/issues/" + issueKey + "/comments",
		status: http.StatusCreated, body: map[string]string{"body": expertPressReplyBody, "ask_id": replied.askID},
	}, replied, false)
}

func (rig *expertPressRig) seedBlockAsk(t *testing.T) expertPressTarget {
	t.Helper()
	created := sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "PRESS", "title": "Expert press ask block", "spec": expertPressBlockSpec, "force": true,
		"actor": map[string]string{"kind": "session", "id": expertPressSession},
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create the ask block's issue: status=%d body=%s", created.Code, created.Body.String())
	}
	issue := decodeBody[struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, created)
	rig.settle(t, issue.PrimaryArtifactID)
	awaitIndexedAskBlock(t, rig.signedIn(), issue.PrimaryArtifactID, expertPressBlockID, expertPressBlockQuestion)
	return expertPressTarget{issueKey: issue.Key, artifactID: issue.PrimaryArtifactID,
		askID: blockAskID(t, rig.signedIn(), issue.Key, expertPressBlockID)}
}

func (rig *expertPressRig) settle(t *testing.T, artifactID string) {
	t.Helper()
	rig.documents.SettleNow(artifactID)
	awaitSettled(t, rig.database, artifactID)
}

type expertPressRig struct {
	server    *server
	database  *store.Store
	handler   http.Handler
	documents *docs.Service
	cookie    *http.Cookie
	sends     *broadcastListener
	sendTrace expertPressRequestTrace

	wantStatements map[string]int
	wantRoundTrips map[string]int
}

func newExpertPressRig(t *testing.T, database *store.Store, sessionsJSON string) *expertPressRig {
	t.Helper()
	return newExpertPressRigWithCache(t, database, sessionsJSON, nil)
}

func newExpertPressRigWithCache(t *testing.T, database *store.Store, sessionsJSON string, cache *identity.Cache) *expertPressRig {
	t.Helper()
	rig := &expertPressRig{database: database}
	listener, sends := newBroadcastListener(t, sessionsJSON, rig.sendTrace.listenerRequestReceived)
	rig.sends = sends
	tracer := expertPressTracer{}
	sessions := peoplestore.NewPgSessionStore(storetest.Traced(t, database.Pool, tracer, nil))
	generation, err := sessions.EnsureSession(t.Context(), signedInLogin)
	if err != nil {
		t.Fatalf("establish cookie session: %v", err)
	}
	seedPeople(t, database, signedInLogin)
	rig.cookie, err = http.ParseSetCookie(auth.IssueSessionCookie(signedInLogin, generation, testSigningKey, true))
	if err != nil {
		t.Fatalf("parse session cookie: %v", err)
	}
	var deps Deps
	var served *server
	rig.handler, _, deps, served = newRegisteredTestServer(t, testServerOptions{
		store:    database,
		tracer:   tracer,
		identity: identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions, Cache: cache},
		envoyURL: listener.URL,
		settle:   xidFixtureSettlesNothing,
		relay:    true,
	})
	rig.server = served
	served.afterDeliveryCommit = func(_ context.Context, write deliveryWrite) {
		if write.PostKind != model.IntentPostMessage {
			return
		}
		testwait.Until(t, "the relay to settle the send's attempt", func() (string, bool) {
			var state string
			if err := database.Pool.QueryRow(t.Context(), `
				select state from message_deliveries where message_id = $1 order by attempt desc limit 1
			`, write.PostID).Scan(&state); err != nil {
				t.Fatalf("read the send's attempt: %v", err)
			}
			return state, state != model.DeliveryStatePending
		})
	}
	var ok bool
	if rig.documents, ok = deps.Docs.(*docs.Service); !ok {
		t.Fatalf("the test server's document service is a %T, want *docs.Service", deps.Docs)
	}
	return rig
}

func (rig *expertPressRig) signedIn() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Del("X-Dispatch-User")
		r.AddCookie(rig.cookie)
		rig.handler.ServeHTTP(w, r)
	})
}

func (rig *expertPressRig) request(t *testing.T, tc expertPressCase) *httptest.ResponseRecorder {
	t.Helper()
	response, _ := rig.traced(t, tc)
	return response
}

func (rig *expertPressRig) traced(t *testing.T, tc expertPressCase) (*httptest.ResponseRecorder, *expertPressRequestTrace) {
	t.Helper()
	request := newDispatchRequest(t, tc.method, tc.path, tc.body, "")
	if tc.bearer {
		request.Header.Set("Authorization", "Bearer agent-token")
	} else {
		request.AddCookie(rig.cookie)
		if !tc.withoutTrees {
			request.Header.Set(displayTreesHeader, "1")
		}
		if tc.method == http.MethodPost {
			request.Header.Set(contracts.DispatchLoginHeader, signedInLogin)
			request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
		}
	}

	trace := &expertPressRequestTrace{}
	ctx := t.Context()
	if tc.importFirst {
		ctx = inbox.WithImportFirst(ctx)
	}
	observeListener := tc.name == expertPressSendName
	if observeListener {
		trace = &rig.sendTrace
		ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
			GetConn: trace.listenerRequestStarted, GotFirstResponseByte: trace.listenerFirstByte,
		})
	}
	request = request.WithContext(context.WithValue(ctx, expertPressTraceKey{}, trace))
	response := httptest.NewRecorder()
	started := time.Now()
	rig.handler.ServeHTTP(response, request)
	elapsed := time.Since(started)
	statements, roundTrips := trace.statementCounter.mark(), trace.roundTrips()
	trace.log(t, request, response, started, elapsed, statements, roundTrips, observeListener)

	body := response.Body.Bytes()
	if response.Code != tc.status {
		snippet := body[:min(512, len(body))]
		t.Fatalf("status=%d, want %d; first %d response bytes: %q", response.Code, tc.status, len(snippet), snippet)
	}
	if rig.wantStatements != nil {
		want, ok := rig.wantStatements[tc.name]
		if !ok {
			t.Fatalf("no expected statement count for %s", tc.name)
		}
		if statements != want {
			t.Errorf("statement count = %d, want %d", statements, want)
		}
	}
	if rig.wantRoundTrips != nil {
		want, ok := rig.wantRoundTrips[tc.name]
		if !ok {
			t.Fatalf("no expected round-trip count for %s", tc.name)
		}
		if roundTrips != want {
			t.Errorf("round-trip count = %d, want %d", roundTrips, want)
		}
	}
	return response, trace
}

func (rig *expertPressRig) send(t *testing.T, sessionID string) *httptest.ResponseRecorder {
	t.Helper()
	response := rig.request(t, expertPressCase{
		name: expertPressSendName, method: http.MethodPost, path: "/api/v1/agents/" + sessionID + "/messages",
		status: http.StatusCreated, body: map[string]string{"body": expertPressSendBody, "delivery": "steer"},
	})
	message := decodeExpertPressBody[model.Message](t, response)
	if len(message.Deliveries) != 1 {
		t.Fatalf("response attempts=%d, want 1", len(message.Deliveries))
	}
	attempt := message.Deliveries[0]
	if attempt.Attempt != 1 || attempt.SessionID != sessionID || attempt.State != "sent" {
		t.Fatalf("response attempt=%d session=%q state=%q, want 1 %q sent", attempt.Attempt, attempt.SessionID, attempt.State, sessionID)
	}
	if got := rig.sends.targets(); !equalStrings(got, []string{sessionID}) {
		t.Fatalf("fake listener sends=%v, want [%s]", got, sessionID)
	}
	var attempts, sent int
	err := rig.database.Pool.QueryRow(t.Context(), `
		select count(*), count(*) filter (
			where attempt = 1 and state = 'sent' and session_id = $2 and envelope_id = $3)
		from message_deliveries where message_id = $1
	`, message.ID, sessionID, "envelope-"+sessionID).Scan(&attempts, &sent)
	if err != nil {
		t.Fatalf("read stored Send attempts: %v", err)
	}
	if attempts != 1 || sent != 1 {
		t.Fatalf("stored Send attempts=%d sent_to_fake=%d, want 1 and 1", attempts, sent)
	}
	t.Logf("attempt=1 state=sent target=%s fake_send_posts=1", sessionID)
	return response
}

func decodeExpertPressBody[T any](t *testing.T, response *httptest.ResponseRecorder) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(response.Body.Bytes(), &value); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	return value
}

type expertPressTraceKey struct{}

type expertPressSpanKind string

const (
	expertPressQuery             expertPressSpanKind = "db_query"
	expertPressBatch             expertPressSpanKind = "db_batch"
	expertPressBatchStatement    expertPressSpanKind = "db_batch_statement_cumulative"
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
		span.record(expertPressBatchStatement, data.SQL, conn, data.Err)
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

func (trace *expertPressRequestTrace) listenerRequestStarted(_ string) {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	trace.listenerFrom = time.Now()
	trace.listenerName = ""
}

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

func (trace *expertPressRequestTrace) log(t *testing.T, request *http.Request, response *httptest.ResponseRecorder, started time.Time, elapsed time.Duration, statements, roundTrips int, observeListener bool) {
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
	t.Logf("%s %s status=%d bytes=%d sha256=%x handler_started_utc=%s handler_elapsed=%s statements=%d round_trips=%d db_client_elapsed_sum=%s db_pool_acquire_elapsed_sum=%s",
		request.Method, request.URL.Path, response.Code, response.Body.Len(), sha256.Sum256(response.Body.Bytes()),
		started.UTC().Format(time.RFC3339Nano), elapsed, statements, roundTrips, dbElapsed, acquireElapsed)
	for _, event := range trace.events {
		offset := event.start.Sub(started)
		switch {
		case event.kind == expertPressListenerFirstByte:
			t.Logf("%s offset=%s elapsed=%s request=%q", event.kind, offset, event.elapsed, event.sql)
		case event.sql != "":
			t.Logf("%s offset=%s elapsed=%s failed=%t backend_pid=%d sql=%q", event.kind, offset, event.elapsed, event.failed,
				event.pid, strings.Join(strings.Fields(event.sql), " "))
		default:
			t.Logf("%s offset=%s elapsed=%s failed=%t backend_pid=%d", event.kind, offset, event.elapsed, event.failed, event.pid)
		}
	}
	if observeListener {
		trace.logFirstAttempt(t, started)
	}
}

func (trace *expertPressRequestTrace) logFirstAttempt(t *testing.T, started time.Time) {
	t.Helper()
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
			t.Logf("first_attempt_client_bounds offset=%s elapsed=%s start=pending_route_lookup_start end=settle_commit_end settle_backend_pid=%d",
				from.Sub(started), event.start.Add(event.elapsed).Sub(from), settlePID)
			return
		}
	}
	t.Log("first_attempt_client_bounds unavailable: pending route lookup, fake send POST or settlement commit marker not found")
}

func TestCookiePrefetchKeepsViewerCredential(t *testing.T) {
	t.Parallel()
	rig := newExpertPressRig(t, storetest.Open(t), agentSessions)
	seedCookieViewerProject(t, rig.database, true)
	const path = "/api/v1/_test/cookie-viewer"
	route := v1Route(rig.server, routeDecl{Method: http.MethodPost, Pattern: path, Auth: authBrowser, Sight: sightFiltered}, nil)
	route.Handler = func(w http.ResponseWriter, r *http.Request) {
		actor, _, err := rig.server.optionalActor(r)
		if err != nil {
			t.Fatal(err)
		}
		browser, err := rig.server.requestViewer(r.Context())
		if err != nil || !viewerReads(browser, "HIDDEN") {
			t.Fatalf("the browser's viewer = %+v, err = %v", browser, err)
		}
		agent := actor
		agent.Act = &model.ActorAct{}
		agent.Credential = &model.Credential{}
		limited, err := rig.server.viewerOf(r.Context(), agent)
		if err != nil || limited.Person != signedInLogin || viewerReads(limited, "HIDDEN") {
			t.Fatalf("the same person's agent viewer = %+v, err = %v; want no HIDDEN", limited, err)
		}
		w.WriteHeader(http.StatusNoContent)
	}
	rig.handler = rig.server.routeHandler(route)
	_, trace := rig.traced(t, expertPressCase{method: http.MethodPost, path: path, status: http.StatusNoContent})
	if got := trace.statementKinds(func(sql string) bool { return sql == access.VisibleProjectsSQL }); !slices.Equal(got, []expertPressSpanKind{expertPressBatchStatement, expertPressQuery}) {
		t.Errorf("viewer lookups = %v, want one batched browser query and one separate agent query", got)
	}
}

func TestCookiePrefetchKeepsRequestKeyLoginAndKey(t *testing.T) {
	t.Parallel()
	rig := newExpertPressRig(t, storetest.Open(t), agentSessions)
	const path, held, other = "/api/v1/_test/cookie-key", "held", "other@example.com"
	holdKeyInFlight(t, rig.database, signedInLogin, held, path, "original digest")
	holdKeyInFlight(t, rig.database, other, "other-held", path, "other digest")
	for _, tc := range []struct {
		name, login, initialKey, key string
		status                       int
		lookups                      []expertPressSpanKind
	}{
		{"matching idle key", signedInLogin, "fresh", "fresh", http.StatusCreated, []expertPressSpanKind{expertPressBatchStatement}},
		{"matching active key", signedInLogin, held, held, http.StatusConflict, []expertPressSpanKind{expertPressBatchStatement, expertPressQuery}},
		{"different key", signedInLogin, "unused", held, http.StatusConflict, []expertPressSpanKind{expertPressBatchStatement, expertPressQuery}},
		{"different login", other, "other-held", "other-held", http.StatusConflict, []expertPressSpanKind{expertPressBatchStatement, expertPressQuery}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			route := v1Route(rig.server, routeDecl{Method: http.MethodPost, Pattern: path, Auth: authBrowser, Sight: sightFiltered}, nil)
			route.Handler = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusCreated) }
			route.KeyedFor = func(r *http.Request) (keyedRoute, bool) {
				r.Header.Set(contracts.IdempotencyKeyHeader, tc.key)
				caller := r.Context().Value(resolvedCallerKey{}).(resolvedCaller)
				caller.actor.ID = tc.login
				*r = *r.WithContext(context.WithValue(r.Context(), resolvedCallerKey{}, caller))
				return keyedRoute{}, false
			}
			trace := &expertPressRequestTrace{}
			const payload = `{"test":true}`
			body := strings.NewReader(payload)
			request := httptest.NewRequest(http.MethodPost, path, body)
			request = request.WithContext(context.WithValue(t.Context(), expertPressTraceKey{}, trace))
			request.AddCookie(rig.cookie)
			request.Header.Set(contracts.IdempotencyKeyHeader, fmt.Sprintf("%q", tc.initialKey))
			request.Header.Set("Expect", "100-continue")
			response := httptest.NewRecorder()
			rig.server.routeHandler(route).ServeHTTP(response, request)
			if response.Code != tc.status {
				t.Fatalf("status = %d, want %d: %s", response.Code, tc.status, response.Body.String())
			}
			if tc.status == http.StatusConflict {
				if body.Len() != len(payload) {
					t.Errorf("the in-flight repeat read %d bytes before refusing a client waiting to continue", len(payload)-body.Len())
				}
				if code, _ := refusalOf(t, response); code != contracts.IdempotencyKeyInFlight {
					t.Fatalf("refusal = %s, want %s", code, contracts.IdempotencyKeyInFlight)
				}
			}
			got := trace.statementKinds(func(sql string) bool {
				return strings.HasPrefix(strings.TrimSpace(sql), "select status is null and coalesce(leased_at")
			})
			if !slices.Equal(got, tc.lookups) {
				t.Errorf("in-flight lookups = %v, want %v", got, tc.lookups)
			}
		})
	}
}

func TestCachedCookieBatchesViewerAndRequestKey(t *testing.T) {
	t.Parallel()
	cache := identity.NewCache(clocktest.New(time.Now()))
	rig := newExpertPressRigWithCache(t, storetest.Open(t), agentSessions, cache)
	issueKey, _ := seedSmallExpertPress(t, rig, unshownText(expertPressStoredComment))
	if _, held := cache.Session(signedInLogin); !held {
		t.Fatal("the fixture did not cache the cookie's session generation")
	}

	const comment, push = "cached-cookie-post-comment", "cached-cookie-get-push"
	rig.wantStatements = map[string]int{comment: 46, push: 0}
	rig.wantRoundTrips = map[string]int{comment: 9, push: 0}
	_, trace := rig.traced(t, expertPressCase{
		name: comment, method: http.MethodPost, path: "/api/v1/issues/" + issueKey + "/comments",
		body: map[string]string{"body": expertPressNewComment}, status: http.StatusCreated,
	})
	if got := trace.statementKinds(func(sql string) bool {
		return sql == access.VisibleProjectsSQL || strings.Contains(sql, "select status is null and coalesce(leased_at")
	}); !slices.Equal(got, []expertPressSpanKind{expertPressBatchStatement, expertPressBatchStatement}) {
		t.Errorf("cached cookie viewer and key lookups = %v, want both in a batch", got)
	}
	rig.request(t, expertPressCase{name: push, method: http.MethodGet, path: "/api/v2/me/push", status: http.StatusOK})
}

func (trace *expertPressRequestTrace) statementKinds(include func(string) bool) []expertPressSpanKind {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	var kinds []expertPressSpanKind
	for _, event := range trace.events {
		if (event.kind == expertPressQuery || event.kind == expertPressBatchStatement) && !event.failed && include(event.sql) {
			kinds = append(kinds, event.kind)
		}
	}
	return kinds
}

func TestCookieViewerUsesTheAPIDatabase(t *testing.T) {
	t.Parallel()
	sessionDatabase, apiDatabase := storetest.Open(t), storetest.Open(t)
	seedCookieViewerProject(t, sessionDatabase, true)
	seedCookieViewerProject(t, apiDatabase, false)
	signIn := identity.CookieIdentity{SigningKey: testSigningKey, Sessions: peoplestore.NewPgSessionStore(sessionDatabase.Pool)}
	if response := probeCookieViewer(t, apiDatabase, signIn); response.Code != http.StatusNoContent || response.Header().Get("Sees-Private-Project") != "false" {
		t.Fatalf("the API viewer inherited the session database's grant: status=%d sees=%q body=%s",
			response.Code, response.Header().Get("Sees-Private-Project"), response.Body.String())
	}
}

func TestCookieViewerReadsAfterSignInRevokesAccess(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedCookieViewerProject(t, database, true)
	signIn := identity.CookieIdentity{
		SigningKey: testSigningKey, Sessions: peoplestore.NewPgSessionStore(database.Pool),
		RecordRequest: func(ctx context.Context, login string) error {
			tag, err := database.Pool.Exec(ctx, `delete from project_access where project_key = 'HIDDEN' and principal_kind = 'person' and principal = $1`, login)
			if err != nil || tag.RowsAffected() != 1 {
				return fmt.Errorf("revoke the grant during sign-in: rows=%d, err=%v", tag.RowsAffected(), err)
			}
			return nil
		},
	}
	if response := probeCookieViewer(t, database, signIn); response.Code != http.StatusNoContent || response.Header().Get("Sees-Private-Project") != "false" {
		t.Fatalf("the viewer kept the grant revoked during sign-in: status=%d sees=%q body=%s",
			response.Code, response.Header().Get("Sees-Private-Project"), response.Body.String())
	}
}

func TestCookieViewerPropagatesFailureAfterSessionRetry(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedCookieViewerProject(t, database, true)
	start := time.Now()
	clock := clocktest.New(start)
	cache := identity.NewCache(clock)
	signIn := identity.CookieIdentity{
		SigningKey: testSigningKey, Sessions: peoplestore.NewPgSessionStore(database.Pool), Cache: cache,
		RecordRequest: func(ctx context.Context, _ string) error {
			if clock.Now().Equal(start) {
				if _, err := database.Pool.Exec(ctx, `alter table project_access rename to unavailable_project_access`); err != nil {
					return err
				}
				clock.Advance(identity.IdentityCacheTTL)
			}
			return nil
		},
	}
	response := probeCookieViewer(t, database, signIn)
	if response.Code != http.StatusInternalServerError {
		t.Fatalf("status=%d sees=%q body=%s, want 500 after the failed access read",
			response.Code, response.Header().Get("Sees-Private-Project"), response.Body.String())
	}
	if claims := countRequestKeys(t, database); claims != 0 {
		t.Errorf("the failed read left %d key claims, want zero", claims)
	}
}

func seedCookieViewerProject(t *testing.T, database *store.Store, grant bool) {
	t.Helper()
	const owner = "project-owner@example.com"
	seedPeople(t, database, signedInLogin, owner)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee, visibility, owner)
		values ('HIDDEN', 'Private project', $1, 'private', $2)
	`, signedInLogin, owner); err != nil {
		t.Fatal(err)
	}
	if !grant {
		return
	}
	if _, err := database.Pool.Exec(t.Context(), `
		insert into project_access (project_key, principal_kind, principal, added_by)
		values ('HIDDEN', 'person', $1, jsonb_build_object('kind', 'user', 'id', $1::text))
	`, signedInLogin); err != nil {
		t.Fatal(err)
	}
}

func probeCookieViewer(t *testing.T, database *store.Store, signIn identity.CookieIdentity) *httptest.ResponseRecorder {
	t.Helper()
	generation, err := signIn.Sessions.EnsureSession(t.Context(), signedInLogin)
	if err != nil {
		t.Fatal(err)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(signedInLogin, generation, testSigningKey, true))
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, served := newRegisteredTestServer(t, testServerOptions{
		store: database, identity: signIn, identityCache: signIn.Cache, identityCacheOff: signIn.Cache == nil,
	})
	const path = "/api/v1/_test/cookie-access"
	route := v1Route(served, routeDecl{Method: http.MethodPost, Pattern: path, Auth: authBrowser, Sight: sightFiltered}, nil)
	route.Handler = func(w http.ResponseWriter, r *http.Request) {
		viewer, err := served.requestViewer(r.Context())
		if err != nil {
			t.Fatal(err)
		}
		w.Header().Set("Sees-Private-Project", fmt.Sprint(viewerReads(viewer, "HIDDEN")))
		w.WriteHeader(http.StatusNoContent)
	}
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, nil)
	request.AddCookie(cookie)
	request.Header.Set(contracts.DispatchLoginHeader, signedInLogin)
	request.Header.Set(contracts.IdempotencyKeyHeader, "cookie-access")
	response := httptest.NewRecorder()
	served.routeHandler(route).ServeHTTP(response, request)
	return response
}

func TestChangedCookieLoginPrecedesKeyLookup(t *testing.T) {
	t.Parallel()
	rig := newExpertPressRig(t, storetest.Open(t), agentSessions)
	issue, _ := seedSmallExpertPress(t, rig, unshownText(expertPressStoredComment))
	trace := &expertPressRequestTrace{}
	request := httptest.NewRequestWithContext(context.WithValue(t.Context(), expertPressTraceKey{}, trace),
		http.MethodPost, "/api/v1/issues/"+issue+"/comments", strings.NewReader(`{"body":"test"}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(contracts.DispatchLoginHeader, "different@example.com")
	request.Header.Set(contracts.IdempotencyKeyHeader, "changed-login")
	request.Header.Set("Expect", "100-continue")
	response := httptest.NewRecorder()
	rig.signedIn().ServeHTTP(response, request)
	if code, _ := refusalOf(t, response); response.Code != http.StatusConflict || code != contracts.DispatchLoginChanged {
		t.Fatalf("status=%d code=%s, want 409 LOGIN_CHANGED: %s", response.Code, code, response.Body.String())
	}
	if kinds := trace.statementKinds(func(sql string) bool { return strings.Contains(sql, "request_keys") }); len(kinds) != 0 {
		t.Errorf("the server accessed request_keys before refusing the changed cookie login: %v", kinds)
	}
	if claims := countRequestKeys(t, rig.database); claims != 0 {
		t.Errorf("the refusal left %d key claims, want zero", claims)
	}
}

type completeOnBodyRead struct {
	io.ReadCloser
	run func()
}

func (reader *completeOnBodyRead) Read(data []byte) (int, error) {
	if reader.run != nil {
		run := reader.run
		reader.run = nil
		run()
	}
	return reader.ReadCloser.Read(data)
}

func TestV2CookieRepeatReplaysAnAnswerCompletedDuringDecode(t *testing.T) {
	t.Parallel()
	rig := newExpertPressRig(t, storetest.Open(t), agentSessions)
	issue, _ := seedSmallExpertPress(t, rig, unshownText(expertPressStoredComment))
	const key = "v2-key-completes-during-decode"
	const body = `{"body":"A comment with a kept response."}`
	request := func() *http.Request {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v2/issues/"+issue+"/comments", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set(contracts.IdempotencyKeyHeader, key)
		r.Header.Set(contracts.DispatchLoginHeader, signedInLogin)
		return r
	}
	first := httptest.NewRecorder()
	rig.signedIn().ServeHTTP(first, request())
	if first.Code != http.StatusCreated {
		t.Fatalf("initial status=%d, want 201: %s", first.Code, first.Body.String())
	}
	var headers json.RawMessage
	var kept []byte
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select headers, response from request_keys where login = $1 and idempotency_key = $2 and status = 201
	`, signedInLogin, key).Scan(&headers, &kept); err != nil {
		t.Fatal(err)
	}
	if tag, err := rig.database.Pool.Exec(t.Context(), `
		update request_keys set status = null, leased_at = now(), headers = null, response = null
		where login = $1 and idempotency_key = $2
	`, signedInLogin, key); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("hold the first response before replay: tag=%s err=%v", tag, err)
	}
	repeat := request()
	repeat.Header.Set("Expect", "100-continue")
	reader := &completeOnBodyRead{ReadCloser: repeat.Body, run: func() {
		if tag, err := rig.database.Pool.Exec(t.Context(), `
			update request_keys set status = 201, leased_at = null, headers = $3::jsonb, response = $4::bytea
			where login = $1 and idempotency_key = $2
		`, signedInLogin, key, headers, kept); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("complete the first response during decode: tag=%s err=%v", tag, err)
		}
	}}
	repeat.Body = reader
	response := httptest.NewRecorder()
	rig.signedIn().ServeHTTP(response, repeat)
	if reader.run != nil {
		t.Fatal("the route did not read the version 2 body")
	}
	if response.Code != http.StatusCreated || !replayed(response) {
		t.Fatalf("repeat status=%d replayed=%t, want 201 replayed: %s", response.Code, replayed(response), response.Body.String())
	}
}
