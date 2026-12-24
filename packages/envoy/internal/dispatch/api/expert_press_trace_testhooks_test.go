//go:build testhooks

package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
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

<<<<<<< ours
// The answer to an ask block in a spec whose room is loaded writes the answer into the block
// through the room, and takes the advisory lock of the block's document for that write once,
// keyed by the document's id: the fork read takes it before it reads the head (docs'
// headUnderDocumentLock), and the append of the write's update, in the same transaction, finds it
// held there (docs' appendUpdatesTx), where a second statement would grant only what the
// transaction already holds.
func TestABlockAnswerTakesItsDocumentsLockOnce(t *testing.T) {
	t.Parallel()
	rig := newExpertPressRig(t, storetest.Open(t), agentSessions)
	createReferenceAPIProject(t, rig.signedIn(), "PRESS")
	block := rig.seedBlockAsk(t)
	awaitQuietDatabase(t, rig.database, false)
	if !slices.Contains(rig.documents.ResidentRooms(), block.artifactID) {
		t.Fatalf("the document service holds no room of %s, want the room its settlement loaded", block.artifactID)
	}
	_, trace := rig.traced(t, expertPressCase{
		name: expertPressBlockAnswer, method: http.MethodPost, path: "/api/v1/asks/" + block.askID + "/answer", status: http.StatusOK,
		body: map[string]any{"selected": []string{"Ship"}, "text": "Ship the sample first."},
	})
	locks := trace.sentAs(documentLockStatement)
	for index, lock := range locks {
		t.Logf("document lock %d: %s with $1=%v", index+1, documentLockStatement, lock.args)
	}
	if len(locks) != 1 || len(locks[0].args) != 1 || fmt.Sprint(locks[0].args[0]) != block.artifactID {
		t.Fatalf("the answer took the document's lock %d times, want once, keyed by the block's document %s", len(locks), block.artifactID)
	}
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

func newExpertPressRig(t *testing.T, database *store.Store, sessionsJSON string) *expertPressRig {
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
	rig.handler, _, deps = newTestServer(t, testServerOptions{
		store:    database,
		tracer:   tracer,
		identity: identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions},
		envoyURL: listener.URL,
		settle:   xidFixtureSettlesNothing,
	})
	var ok bool
	if rig.documents, ok = deps.Docs.(*docs.Service); !ok {
		t.Fatalf("the test server's document service is a %T, want *docs.Service", deps.Docs)
	}
	return rig
}

||||||| base
=======
// If this test fails because it is brittle, delete it.
>>>>>>> theirs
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

	// The hidden-target check (withinSeenTarget) on the answers and the comment posts reads that
	rig.wantStatements = map[string]int{
		"cookie-get-ask":             13,
		"bearer-get-ask":             11,
		expertPressColdComments:      6,
		expertPressKeptComments:      9,
		"cookie-post-answer":         36,
		"cookie-post-comment":        35,
		expertPressSendName:          26,
		expertPressBlockAnswer:       50,
		expertPressBlockAnswerChange: 56,
		expertPressAskReply:          37,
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
		"cookie-post-answer":         12,
		"cookie-post-comment":        11,
		expertPressSendName:          12,
		expertPressBlockAnswer:       17,
		expertPressBlockAnswerChange: 21,
		expertPressAskReply:          12,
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
				trace.mu.Lock()
				defer trace.mu.Unlock()
				viewerReads := 0
				for _, event := range trace.events {
					if event.kind == expertPressQuery && event.sql == access.VisibleProjectsSQL && !event.failed {
						viewerReads++
					}
				}
				if viewerReads != 1 {
					t.Errorf("standalone viewer gate queries = %d, want 1", viewerReads)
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

func seedSmallExpertPress(t *testing.T, rig *expertPressRig, commentBody string) (issueKey, askID string) {
	t.Helper()
	issueKey = commentingIssue(t, rig.signedIn(), "PRESS", commentBody)
	askID = openAskAs(t, rig.handler, issueKey, expertPressSession, "Proceed with the **sample**?")

	forgetExpertPressCommentTree(t, rig.database, commentBody)
	return issueKey, askID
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

func (trace *expertPressRequestTrace) listenerRequestReceived(_ http.ResponseWriter, r *http.Request) bool {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	if !trace.listenerFrom.IsZero() {
		trace.listenerName = r.Method + " " + r.URL.Path
	}
	return false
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

<<<<<<< ours
const documentLockStatement = "select pg_advisory_xact_lock(hashtext($1))"

func (c *statementCounter) sentAs(sql string) []sentStatement {
	c.mu.Lock()
	defer c.mu.Unlock()
	var sent []sentStatement
	for _, statement := range c.sent {
		if strings.Join(strings.Fields(statement.sql), " ") == sql {
			sent = append(sent, statement)
		}
	}
	return sent
}

||||||| base
const documentLockStatement = "select pg_advisory_xact_lock(hashtext($1))"

// The answer to an ask block in a spec whose room is loaded writes the answer into the block
// through the room, and takes the advisory lock of the block's document for that write once,
// keyed by the document's id: the fork read takes it before it reads the head (docs'
// headUnderDocumentLock), and the append of the write's update, in the same transaction, finds it
// held there (docs' appendUpdatesTx), where a second statement would grant only what the
// transaction already holds.
func TestABlockAnswerTakesItsDocumentsLockOnce(t *testing.T) {
	t.Parallel()
	rig := newExpertPressRig(t, storetest.Open(t), agentSessions)
	createReferenceAPIProject(t, rig.signedIn(), "PRESS")
	block := rig.seedBlockAsk(t)
	awaitQuietDatabase(t, rig.database, false)
	if !slices.Contains(rig.documents.ResidentRooms(), block.artifactID) {
		t.Fatalf("the document service holds no room of %s, want the room its settlement loaded", block.artifactID)
	}
	_, trace := rig.traced(t, expertPressCase{
		name: expertPressBlockAnswer, method: http.MethodPost, path: "/api/v1/asks/" + block.askID + "/answer", status: http.StatusOK,
		body: map[string]any{"selected": []string{"Ship"}, "text": "Ship the sample first."},
	})
	locks := trace.sentAs(documentLockStatement)
	for index, lock := range locks {
		t.Logf("document lock %d: %s with $1=%v", index+1, documentLockStatement, lock.args)
	}
	if len(locks) != 1 || len(locks[0].args) != 1 || fmt.Sprint(locks[0].args[0]) != block.artifactID {
		t.Fatalf("the answer took the document's lock %d times, want once, keyed by the block's document %s", len(locks), block.artifactID)
	}
}

func (c *statementCounter) sentAs(sql string) []sentStatement {
	c.mu.Lock()
	defer c.mu.Unlock()
	var sent []sentStatement
	for _, statement := range c.sent {
		if strings.Join(strings.Fields(statement.sql), " ") == sql {
			sent = append(sent, statement)
		}
	}
	return sent
}

=======
>>>>>>> theirs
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

func forgetExpertPressCommentTree(t *testing.T, database *store.Store, body string) {
	t.Helper()
	awaitQuietDatabase(t, database, false)
	sum := pmdoc.TextSum(body)
	if _, err := database.Pool.Exec(t.Context(), `delete from text_trees where sum = $1`, sum[:]); err != nil {
		t.Fatalf("forget the comment's stored tree: %v", err)
	}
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
	database  *store.Store
	handler   http.Handler
	documents *docs.Service
	cookie    *http.Cookie
	sends     *broadcastListener
	sendTrace expertPressRequestTrace

	wantStatements map[string]int
	wantRoundTrips map[string]int
}

<<<<<<< ours
||||||| base
func newExpertPressRig(t *testing.T, database *store.Store, sessionsJSON string) *expertPressRig {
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
	rig.handler, _, deps = newTestServer(t, testServerOptions{
		store:    database,
		tracer:   tracer,
		identity: identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions},
		envoyURL: listener.URL,
		settle:   xidFixtureSettlesNothing,
	})
	var ok bool
	if rig.documents, ok = deps.Docs.(*docs.Service); !ok {
		t.Fatalf("the test server's document service is a %T, want *docs.Service", deps.Docs)
	}
	return rig
}

=======
func newExpertPressRig(t *testing.T, database *store.Store, sessionsJSON string) *expertPressRig {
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
		identity: identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions},
		envoyURL: listener.URL,
		settle:   xidFixtureSettlesNothing,
		relay:    true,
	})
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

>>>>>>> theirs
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

func (trace *expertPressRequestTrace) listenerRequestStarted(_ string) {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	trace.listenerFrom = time.Now()
	trace.listenerName = ""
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
