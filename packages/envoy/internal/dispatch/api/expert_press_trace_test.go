package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"path/filepath"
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
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/testwait"
)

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
	// closed and retired read once, and send the read of the block's copies and the live processes
	// in one batch after it (docs' SettleCopiesOf, blockWriteReads); the write's fork read takes the
	// issue's state from that lock's read (allowWriteInject). That read reads the head as the append
	// gate reads it under the document's lock, which the transaction holds from its hold, and keeps
	// both for the write's append (docs' headUnderDocumentLock, appendUpdatesTx); the write reads the
	// document's open anchored asks and comments in one batch (openAnchoredMarks); and the
	// change's load reads the document's stamp with the count and bytes of its stored updates,
	// then reads those updates to fold them (docs' loadStored, foldRead).
	// An answer whose question still cites what it cited queues no reconciliation of the
	// question's references, and settles what the ask owes the reference queues in the statement
	// that ends its parts' index (docs' planAskPartsCounted).
	// Every write but the Send holds its owner before its transaction begins: it sets the hold's
	// lock timeout and takes its session lock in one batch, then, its transaction begun, takes the
	// lock over at transaction level and unlocks the session in another (store.Pool.BeginHolding),
	// and the answers look up their ask's owner on the pool before that hold (beginAskClosing). An
	// answer also reads the database's time before its owner wait, for its answerer's read mark,
	// which the read of the ask's row names as that read mark in the statement that reads the
	// transaction's now() (readTransitionAsk). The answers to the ask block also hold the block's
	// document before the transaction begins (beginAskClosing, docs.LiveWriteReservation): on the
	// held connection the flush reads the document's stored head and the room's members, the room's
	// session lock takes a batch of its own after it, and the transaction takes the room over with
	// the owner, so neither the fork read nor the append sends the room's lock. The document is
	// prepared before the first attempt (withPreparedWrite), so the change of the block's answer,
	// which finds no room of the document, writes in its first attempt; the preparation weighs the
	// document's stored history, loads it in the read-only transaction above and weighs it again
	// (docs.Preparation.Again), and the attempt checks the prepared read against the stored head
	// under the document's lock before it writes (docs' currentPrepared).
	// The ask GET reads its inbound count and its parts' ids in one batch, after the setting that
	// takes the count's generic plan (attachAskReadFields).
	// The comment list read once the writes changed it builds from the list its cold read kept: the
	// session and the validator, then one read-only snapshot (its begin, the marks past the kept
	// watermark, the marked rows, their side tables and its commit), then the trees of the new rows.
	// A read of stored display trees sends its statement_timeout and its statement by the names its
	// connection prepared them under in one batch, one round trip of two statements
	// (texttrees.Table.readSlice); every connection of the rig's server prepares them as it
	// connects (newExpertPressRig).
	// Each request also resolves its caller's viewer once, in the sight gate before its handler
	// (holdToSight, access.VisibleProjectsSQL): one statement and one round trip of every count.
	// The hidden-target check (withinSeenTarget) on the answers and the comment posts reads that
	// same viewer, so it adds no statement here, where no project is private and that viewer sees
	// every row; where one is, it reads whether the caller sees the ask or the issue too
	// (seenAskStatement, seenIssueStatement).
	// The Send commits its attempt and its delivery intent and sends nothing itself: after its
	// commit it reads its attempt once the outbox's relay has settled it (the rig's
	// afterDeliveryCommit), then the receipt that settle appended (awaitRelayOutcome, relayReceipts),
	// and the listener's send and its settle are the relay's, on no request (dispatch://INFRA-7343).
	// The change of the block's answer rewrites the answer's part, a block the ask's index held, so
	// its batch ends with the mark of the replies naming that part (refs.ItemIndexing.Queue), a try
	// of three statements in the batch's last round trip: its 1 ms bound, the mark and the restore
	// (store.WriteBatch.QueueLast); the first answer only adds the part, which no reply names yet,
	// and marks nothing.
	rig.wantStatements = map[string]int{
		"cookie-get-ask":             14,
		"bearer-get-ask":             11,
		expertPressColdComments:      7,
		expertPressKeptComments:      10,
		"cookie-post-answer":         42,
		"cookie-post-comment":        39,
		expertPressSendName:          26,
		expertPressBlockAnswer:       60,
		expertPressBlockAnswerChange: 70,
		expertPressAskReply:          41,
		// The scope gate authenticates the cookie once and carries its caller to the handler.
		// The sight gate reads the viewer once. The two data statements also resolve project
		// visibility inside their own reads. The list's import shape (importFirst) adds the
		// exporting transaction's begin, snapshot export and ask statement, the importing
		// transaction's begin, snapshot import and thread statement, and each transaction's
		// rollback. Counts add the two count statements, without a transaction. Display
		// trees change none of these counts.
		// The list's other shape, the thread statement on the
		// exporter's own transaction, is pinned on a pool of one connection
		// (inbox.TestReadIsTwoStatementsOverOneSnapshot). The shared agent token holds no person
		// scope, so the subtest reads as the page does, by the cookie.
		meInboxCookieList:          10,
		meInboxCookieListNoTrees:   10,
		meInboxCookieCounts:        4,
		meInboxCookieCountsNoTrees: 4,
	}
	rig.wantRoundTrips = map[string]int{
		"cookie-get-ask":             11,
		"bearer-get-ask":             9,
		expertPressColdComments:      6,
		expertPressKeptComments:      9,
		"cookie-post-answer":         16,
		"cookie-post-comment":        13,
		expertPressSendName:          12,
		expertPressBlockAnswer:       23,
		expertPressBlockAnswerChange: 29,
		expertPressAskReply:          14,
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

// The me inbox subtest's requests: the one Inbox read, as the list and as the counts alone, by the
// cookie, with display trees and without.
const (
	meInboxCookieList          = "cookie-get-me-inbox"
	meInboxCookieListNoTrees   = "cookie-get-me-inbox-no-trees"
	meInboxCookieCounts        = "cookie-get-me-inbox-counts"
	meInboxCookieCountsNoTrees = "cookie-get-me-inbox-counts-no-trees"
)

// readKeptComments reads issueKey's comment list again once writes changed it, after the
// background work those writes handed the server has run.
func (rig *expertPressRig) readKeptComments(t *testing.T, issueKey string) *httptest.ResponseRecorder {
	t.Helper()
	awaitQuietDatabase(t, rig.database, false)
	return rig.request(t, expertPressCase{name: expertPressKeptComments, method: http.MethodGet,
		path: "/api/v1/issues/" + issueKey + "/comments", status: http.StatusOK})
}

// documentLockStatement is the statement that takes a document's advisory lock in a transaction
// (docs' lockDocumentRoom), whose one argument is the document's id.
const documentLockStatement = "select pg_advisory_xact_lock(hashtext($1))"

// The answer to an ask block in a spec whose room is loaded writes the answer into the block
// through the room, and takes the advisory lock of the block's document for that write once,
// keyed by the document's id: its transaction takes the lock over from the hold it begins with
// (beginAskClosing, docs.LiveWriteReservation), so neither the fork read of the head (docs'
// headUnderDocumentLock) nor the append of the write's update (docs' appendUpdatesTx) sends it
// again, where a second statement would grant only what the transaction already holds.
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

// sentAs is every statement sent whose text, its whitespace aside, is sql, with its arguments.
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
	name, method, path string
	body               any
	status             int
	bearer             bool
	treePath           string
	// withoutTrees sends a cookie request without Dispatch-Trees; importFirst holds the Inbox
	// read's ask statement until its importer holds a connection (inbox.WithImportFirst), so the
	// read takes its import shape whichever half would end first.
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

	// No GET has filled the list cache. The seed write does not fill the process tree
	// cache, but it stores the tree in Postgres. Remove that row for a cold tree read too.
	forgetExpertPressCommentTree(t, rig.database, commentBody)
	return issueKey, askID
}

// forgetExpertPressCommentTree deletes the stored tree of body, once the store of it that body's
// write handed the server's background work (storeTreesDetached) has run, so a later read of
// body finds no tree in the table.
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

// The write shapes runPreparedWrites measures, each on a target it prepares for the shape.
const (
	expertPressBlockAnswer       = "cookie-post-block-answer"
	expertPressBlockAnswerChange = "cookie-post-block-answer-change"
	expertPressAskReply          = "cookie-post-ask-reply"
	expertPressBlockID           = "press-order"
	expertPressBlockQuestion     = "Should the sample ship before its review?"
	expertPressReplyBody         = "A **new** reply in the ask's thread for the expert press trace."
)

// expertPressPreparedWrites names the write shapes runPreparedWrites measures, in its order.
var expertPressPreparedWrites = []string{expertPressBlockAnswer, expertPressBlockAnswerChange, expertPressAskReply}

// expertPressBlockSpec is the spec an agent files an issue with: context, then an ask block for
// the person, as an agent writes a design question into a spec.
const expertPressBlockSpec = "Context for the question below.\n\n" +
	":::ask{#" + expertPressBlockID + " urgency=\"med\" multiple=\"false\"}\n" + expertPressBlockQuestion + "\n\n" +
	"- Ship: The sample ships first.\n- Hold: The review comes first.\n:::\n"

// expertPressTarget is the ask a prepared write answers or replies to, its issue, and the document
// that holds the ask's block, empty for an ask that has none.
type expertPressTarget struct {
	issueKey, askID, artifactID string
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

// seedBlockAsk files an issue as the rig's agent with an ask block in its spec, and settles the
// document, whose settlement indexes the block as an ask and leaves the document's room loaded.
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

// settle runs the settlement the document owes now, rather than at the end of the rig's settle
// delay, which no test outlasts, and waits until the document owes none.
func (rig *expertPressRig) settle(t *testing.T, artifactID string) {
	t.Helper()
	rig.documents.SettleNow(artifactID)
	awaitSettled(t, rig.database, artifactID)
}

type expertPressRig struct {
	database    *store.Store
	handler     http.Handler
	documents   *docs.Service
	cookie      *http.Cookie
	sends       *broadcastListener
	sendTrace   expertPressRequestTrace // One Send per rig, the only listener request we time.
	responseDir string

	// Only set for TestExpertPressStatementCounts.
	wantStatements map[string]int
	wantRoundTrips map[string]int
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
	// a test settles a document when it needs it settled (settle). The relay runs beside the
	// server: the baseline's answers carry each press's side question as the relay sent it. Every
	// connection of the server's pool prepares the read of stored display trees as it connects
	// (texttrees.PrepareReadForTest), as a connection's first such read does: a read on a connection
	// that has not prepared it costs the transaction that prepares it beside its one batch, so a
	// request's counts would turn on which connection it took.
	reopened := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = tracer
		connected := config.AfterConnect
		config.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
			if connected != nil {
				if err := connected(ctx, conn); err != nil {
					return err
				}
			}
			return texttrees.PrepareReadForTest(ctx, conn)
		}
	})
	var deps Deps
	var served *server
	rig.handler, _, deps, served = newRegisteredTestServer(t, testServerOptions{
		store:    reopened,
		identity: identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions},
		envoyURL: listener.URL,
		settle:   xidFixtureSettlesNothing,
		relay:    true,
	})
	// A Send commits its delivery intent and sends nothing itself; its request then reads its
	// attempt until the outbox's relay beside the server has settled it (awaitRelayOutcome): once
	// where the relay settled first, twice where it settled while the request waited. The rig holds
	// each such request between its commit and its wait until the relay has settled the attempt,
	// read on a context no trace counts, so the request reads it once, settled, on every run.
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

// signedIn serves a setup request as the rig's signed-in person, with the same real cookie the
// measured browser requests carry in place of the X-Dispatch-User header the rig's cookie
// identity does not read.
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

// traced serves tc as request does, and answers the trace of the statements the request sent too.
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
	if rig.responseDir != "" {
		path := filepath.Join(rig.responseDir, tc.name+".json")
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatalf("save response bytes: %v", err)
		}
		t.Logf("raw_response=%s", path)
	}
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
	// These are sums of client-side spans, which can overlap. Count a batch's span
	// once in the sum. Query spans include consumption of rows, not just server work.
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

// Bound the first attempt on the baseline path from the pending route lookup to
// completion of the settlement COMMIT on the UPDATE's connection. This includes
// both listener calls, Dispatch work and database waits, not receipt by an agent.
// A path with different SQL markers should not manufacture the same measurement.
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
