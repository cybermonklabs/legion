//go:build testhooks

package api

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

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

// runPreparedWrites measures the write shapes whose targets the case lists cannot hold, each target
// prepared outside its measured request: the first answer to an ask block in an issue's spec while
// the document's room is loaded, a change of that answer once the room is unloaded, and a reply in
// the thread of an ask that holds two replies already. Before each measured request it waits out
// the work the server runs past its requests, so none of it runs beside the request. check, where
// it is given, reads each response.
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
	// The person's page reads the ask before it changes the answer, and names the answer it read.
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
	// Trace the cookie's lookup pool as well as the server's traced pool.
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
	// The settle delay is past every -timeout this package runs under (xidFixtureSettlesNothing),
	// so no settlement runs on its own timer during a test and the quiet wait counts none armed;
	// a test settles a document when it needs it settled (settle).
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

func TestExpertPressStatementCounts(t *testing.T) {
	t.Parallel()
	rig := newExpertPressRig(t, storetest.Open(t), agentSessions)
	issueKey, askID := seedSmallExpertPress(t, rig, unshownText(expertPressStoredComment))

	// Exercise list hydration with distinct cold bodies, and thread hydration with
	// two replies and two followers. Setup stays outside the measured requests.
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

	// Nonempty ask reply chains add one batched side-table read to each ask GET. The answer
	// and the comment post each also run the settle of the relayed forms queues, the Decisions
	// page's and the store forms' (refs.settleRelayedFormsStatement, kept for one release). Each of
	// the three writes also runs the supertag check of the graph nodes it writes (graphstore's
	// supertag_check.go), and the Send writes its request key to a table of its own
	// (message_send_request_keys). The answer, by the person it records as answering, also
	// dismisses that person's own reply thread (ownReplyDismissal). The answers to the ask block
	// also write the answer into the spec through its room, in the answer's own transaction, and
	// the change, made once that room is unloaded, first loads the document in a read-only
	// transaction of its own. A round trip is one query or one whole batch (roundTrips), so the
	// statements a batch holds count once there. The answers read the ask after its owner's lock in
	// one batch, with the transaction's now() in the ask's own row (readTransitionAsk), and no
	// write stores its display trees on its request: the server's background work stores them
	// (storeTreesDetached), on a context this trace does not count. The answers to the ask block
	// take the document's owner from the ask's row too, take the document owner's lock with its
	// closed and retired read once, and send the read of the block's copies, the live processes
	// and the room's members in one batch after it (docs' SettleCopiesOf, blockWriteReads); the
	// write's fork read takes the issue's state from that lock's read (allowWriteInject). That read
	// takes the document's lock once, reads the head as the append gate reads it, and keeps both
	// for the write's append (docs' headUnderDocumentLock, appendUpdatesTx); the write reads the
	// document's open anchored asks and comments in one batch (openAnchoredMarks); and the
	// change's load reads the document's stamp with the count and bytes of its stored updates,
	// then reads those updates to fold them (docs' loadStored, foldRead).
	// An answer whose question still cites what it cited queues no reconciliation of the
	// question's references, and settles what the ask owes the reference queues in the statement
	// that ends its parts' index (docs' planAskPartsCounted).
	// The ask GET reads its inbound count and its parts' ids in one batch, after the setting that
	// takes the count's generic plan (attachAskReadFields).
	// The comment list read once the writes changed it builds from the list its cold read kept: the
	// session and the validator, then one read-only snapshot (its begin, the marks past the kept
	// watermark, the marked rows, their side tables and its commit), then the trees of the new rows.
	rig.wantStatements = map[string]int{
		"cookie-get-ask":             12,
		"bearer-get-ask":             10,
		expertPressColdComments:      5,
		expertPressKeptComments:      8,
		"cookie-post-answer":         35,
		"cookie-post-comment":        34,
		expertPressSendName:          36,
		expertPressBlockAnswer:       49,
		expertPressBlockAnswerChange: 54,
		expertPressAskReply:          36,
	}
	rig.wantRoundTrips = map[string]int{
		"cookie-get-ask":             10,
		"bearer-get-ask":             8,
		expertPressColdComments:      5,
		expertPressKeptComments:      8,
		"cookie-post-answer":         11,
		"cookie-post-comment":        10,
		expertPressSendName:          21,
		expertPressBlockAnswer:       16,
		expertPressBlockAnswerChange: 20,
		expertPressAskReply:          11,
	}
	reads, writes := smallExpertPressCases(issueKey, askID)
	for _, cases := range [][]expertPressCase{reads, writes} {
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) { rig.request(t, tc) })
		}
	}
	t.Run(expertPressSendName, func(t *testing.T) { rig.send(t, expertPressSession) })
	rig.runPreparedWrites(t, issueKey, nil)
	// A comment of a text no other test writes, posted without display trees, leaves the kept read
	// a new row whose tree is in no process cache, however the parallel tests that write the
	// cases' texts have run, so the read reads the new rows' trees.
	response = sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/comments", map[string]any{
		"body":  unshownText("A **kept** list's new comment for the statement count."),
		"actor": map[string]string{"kind": "session", "id": expertPressSession},
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("create the kept list's new comment: status=%d body=%s", response.Code, response.Body.String())
	}
	// The comment list read again once the writes above changed it builds from the list its cold
	// read kept (comment_list_rows.go): in one snapshot it reads the comments marked since, with
	// their side tables, and keeps every other row.
	t.Run(expertPressKeptComments, func(t *testing.T) { rig.readKeptComments(t, issueKey) })
}

func seedSmallExpertPress(t *testing.T, rig *expertPressRig, commentBody string) (issueKey, askID string) {
	t.Helper()
	issueKey = commentingIssue(t, rig.signedIn(), "PRESS", commentBody)
	askID = openAskAs(t, rig.handler, issueKey, expertPressSession, "Proceed with the **sample**?")

	// No GET has filled the list cache. The seed write does not fill the process tree
	// cache, but it stores the tree in Postgres. Remove that row for a cold tree read too.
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
