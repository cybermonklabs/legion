package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A write that committed before the caller's write-request bound ended its wait is answered with
// what it stored, not refused: a message stored before its send, whose send waits on the issue's
// owner lock past the bound, is answered 201 with the message and its delivery attempt still
// pending, which the delivery sweep sends once it is owed (storedMessageSendCut). A 503 there
// would tell its caller to make the write again, and an unkeyed caller that did would store the
// message twice. A Retry of a message's delivery or of a comment mention's follows the same rule:
// ended before its attempt commits (recordPendingMessageDelivery, claimCommentDeliveryAttempt),
// it is refused 503 DOC_SERVICE_UNAVAILABLE with the database unchanged; ended after its attempt
// committed and was sent (completeMessageDelivery, completeCommentDelivery), it is answered 201
// with the attempt as stored, still pending, and the server finishes that settle in the
// background once the lock is free (finishCutSettle): the attempt reads sent with its one
// receipt, and one its session answered meanwhile carries the one receipt that reply left owed,
// which nothing else appends. So is a message or a Retry whose queued publish the exit deadline
// cut off after its session replied, whose read of the replied attempt the bound ends
// (deliverMessageResuming): it is answered 201 with what is stored, and the server appends in
// the background the one receipt that reply left owed.
//
// In each row another transaction holds the issue's owner lock past the bound, and the request
// is marked as begun the bound less left ago (markedSince), so it queues on the lock with that
// much of the bound ahead: the answer comes while the lock is still held, no earlier than the
// bound, which a wait that ended with the lock could not give.
func TestASendTheBoundEndsAfterItsWriteCommittedIsAnsweredWithWhatWasStored(t *testing.T) {
	t.Parallel()
	// What is left of the bound when a request is marked: time for it to commit what it stores
	// and reach the lock on a runner the package's parallel tests load.
	const left = 10 * time.Second
	const messages = "POST /api/v1/issues/{key}/messages"
	send := map[string]any{"body": "Status?", "target": "session:s1", "delivery": "steer"}
	// A session no store of the listener's holds, so Dispatch queues the message itself
	// (queueForUnknownSession).
	queued := map[string]any{"body": "Can you pick up the deploy?", "target": "session:ghost", "delivery": "steer"}

	t.Run("createStoredMessage: a message to a session on an issue", func(t *testing.T) {
		t.Parallel()
		// The listener stub holds the send's session lookup, which runs once the message's own
		// transaction has committed and before the send's claim takes the issue's owner lock
		// (deliverMessageResuming): the holder takes the lock there, so the message's own
		// transaction never waits on it.
		var armed atomic.Bool
		looking := make(chan struct{}, 1)
		locked, lock := heldUntilReleased(t)
		listener, _ := newBroadcastListener(t, agentSessions, func(_ http.ResponseWriter, r *http.Request) bool {
			if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/") && armed.CompareAndSwap(true, false) {
				looking <- struct{}{}
				<-locked
			}
			return false
		})
		handler, database, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL})
		issue := createTestIssue(t, handler, "SEND", "A message whose send the bound ends")
		posts := routeServed(t, served, messages, markedSince(docs.WriteRequestBound-left))
		// Nothing else of the server's waits on the issue's owner lock once it is held, so the
		// waiter the row sees is the send's.
		awaitNoSettlementOwed(t, database)
		awaitBackgroundWrites(t, served)

		armed.Store(true)
		responses := make(chan *httptest.ResponseRecorder, 1)
		marking := time.Now()
		serveInBackground(t, posts, newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+issue+"/messages", send, "alice"), responses)
		testwait.Until(t, "the message's send to look its session up once the message committed", func() (struct{}, bool) {
			select {
			case early := <-responses:
				t.Fatalf("the message was answered %d %s before its send looked its session up", early.Code, early.Body.String())
			case <-looking:
				return struct{}{}, true
			default:
			}
			return struct{}{}, false
		})
		holder := holdIssueOwnerLock(t, database, issue)
		lock()

		response := answerWhileTheLockIsHeld(t, database, "the message's send", responses, marking, left)
		message := requireStoredWithItsAttemptPending(t, "the message whose send the bound ended", response, database, issue)
		if replayed(response) {
			t.Errorf("the message was answered as a replay, want the request's own answer")
		}
		if err := holder.Rollback(context.Background()); err != nil {
			t.Fatalf("let go of %s's owner lock: %v", issue, err)
		}
		requireOneMessageWithAttemptPending(t, database, issue, message.ID)
	})

	t.Run("sendHeldMessageOn: a repeat of a keyed message an earlier attempt stored", func(t *testing.T) {
		t.Parallel()
		listener, _ := newBroadcastListener(t, agentSessions)
		handler, database, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL})
		issue := createTestIssue(t, handler, "SEND", "A repeat whose send the bound ends")
		const key = "held-send"
		path := "/api/v1/issues/" + issue + "/messages"
		first := keyedRequest(t, handler, http.MethodPost, path, send, "alice", key)
		if first.Code != http.StatusCreated {
			t.Fatalf("the first post: status=%d body=%s", first.Code, first.Body.String())
		}
		// Its sender died between its send and its settle: the attempt is pending under a claim
		// that lapsed, so the repeat owes it (sendHeldMessageOn, owedMessageAttempts).
		stored := decodeBody[model.Message](t, first)
		strandMessageAttempt(t, database, stored.ID)
		repeats := keyedRouteServed(t, served, messages, markedSince(docs.WriteRequestBound-left))
		awaitNoSettlementOwed(t, database)
		awaitBackgroundWrites(t, served)
		holder := holdIssueOwnerLock(t, database, issue)

		repeat := newDispatchRequest(t, http.MethodPost, path, send, "alice")
		repeat.Header.Set(contracts.IdempotencyKeyHeader, key)
		responses := make(chan *httptest.ResponseRecorder, 1)
		marking := time.Now()
		serveInBackground(t, repeats, repeat, responses)
		response := answerWhileTheLockIsHeld(t, database, "the repeat's send", responses, marking, left)
		message := requireStoredWithItsAttemptPending(t, "the repeat whose send the bound ended", response, database, issue)
		if !replayed(response) || message.ID != stored.ID {
			t.Errorf("the repeat answered message %s replayed=%v, want the stored %s replayed", message.ID, replayed(response), stored.ID)
		}
		if err := holder.Rollback(context.Background()); err != nil {
			t.Fatalf("let go of %s's owner lock: %v", issue, err)
		}
		requireOneMessageWithAttemptPending(t, database, issue, stored.ID)
	})

	t.Run("retryMessageDelivery: a Retry of a message's delivery", func(t *testing.T) {
		t.Parallel()
		listener, _ := newBroadcastListener(t, agentSessions)
		handler, database, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL})
		issue := createTestIssue(t, handler, "SEND", "A Retry the bound ends")
		message := createIssueMessage(t, handler, issue, send, "alice")
		retries := routeServed(t, served, "POST /api/v1/messages/{id}/deliveries", markedSince(docs.WriteRequestBound-left))
		requireRefusedWithNothingChanged(t, database, served, issue, retries, "the Retry of the message's delivery", left,
			newDispatchRequest(t, http.MethodPost, "/api/v1/messages/"+message.ID+"/deliveries", map[string]any{"delivery": "steer"}, "alice"))
	})

	t.Run("retryCommentMention: a Retry of a comment mention's delivery", func(t *testing.T) {
		t.Parallel()
		listener, _ := newBroadcastListener(t, agentSessions)
		handler, database, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL})
		issue := createTestIssue(t, handler, "SEND", "A mention's Retry the bound ends")
		comment := decodeMentionedComment(t, postMentionedComment(t, handler, issue, map[string]any{
			"body": "@s1 look", "delivery": "steer", "mentions": []map[string]string{{"target": "session:s1"}},
		}))
		settledCommentDeliveries(t, database, comment.ID)
		retries := routeServed(t, served, "POST /api/v1/comments/{id}/deliveries", markedSince(docs.WriteRequestBound-left))
		requireRefusedWithNothingChanged(t, database, served, issue, retries, "the Retry of the comment mention's delivery", left,
			newDispatchRequest(t, http.MethodPost, "/api/v1/comments/"+comment.ID+"/deliveries", map[string]any{
				"target": "session:s1", "delivery": "steer",
			}, "alice"))
	})

	t.Run("retryMessageDelivery: a Retry whose settle the bound ends after its attempt was sent", func(t *testing.T) {
		t.Parallel()
		rig := newHeldSendRig(t)
		issue, message, attempt, holder := rig.cutMessageRetry(t, "A message Retry whose settle the bound ends", send, left)
		stored := readMessageDelivery(t, rig.database, message.ID, 2)
		if stored.State != "pending" || stored.Attempt != attempt.Attempt || stored.Delivery != attempt.Delivery {
			t.Errorf("stored attempt 2 is %+v, answered %+v", stored, attempt)
		}
		if err := holder.Rollback(context.Background()); err != nil {
			t.Fatalf("let go of %s's owner lock: %v", issue, err)
		}
		// The server finishes the settle the bound ended once the lock is free.
		awaitBackgroundWrites(t, rig.served)
		if want := []string{"s1", "s1"}; !slices.Equal(rig.sent.targets(), want) {
			t.Errorf("listener sends = %q, want %q (initial send and Retry send)", rig.sent.targets(), want)
		}
		requireIssueMessageAttempts(t, rig.database, issue, []string{message.ID + " 1 sent", message.ID + " 2 sent"})
		requireMessageAttemptReceipt(t, rig.database, message.ID, 2, "sent/")
	})

	t.Run("retryCommentMention: a Retry whose settle the bound ends after its attempt was sent", func(t *testing.T) {
		t.Parallel()
		rig := newHeldSendRig(t)
		issue, comment, attempt, holder := rig.cutMentionRetry(t, "A mention Retry whose settle the bound ends", left)
		stored, err := loadCommentDelivery(context.Background(), rig.database.Pool, comment.ID, "session:s1", 2)
		if err != nil {
			t.Fatalf("read stored comment attempt 2: %v", err)
		}
		if stored.State != "pending" || stored.Attempt != attempt.Attempt || stored.Delivery != attempt.Delivery {
			t.Errorf("stored attempt 2 is %+v, answered %+v", stored, attempt)
		}
		if err := holder.Rollback(context.Background()); err != nil {
			t.Fatalf("let go of %s's owner lock: %v", issue, err)
		}
		// The server finishes the settle the bound ended once the lock is free.
		awaitBackgroundWrites(t, rig.served)
		if want := []string{"s1", "s1"}; !slices.Equal(rig.sent.targets(), want) {
			t.Errorf("listener sends = %q, want %q (initial send and Retry send)", rig.sent.targets(), want)
		}
		requireIssueCommentAttempts(t, rig.database, issue, []string{comment.ID + " session:s1 1 sent", comment.ID + " session:s1 2 sent"})
		requireCommentAttemptReceipt(t, rig.database, comment.ID, "session:s1", 2, "sent///s1")
	})

	t.Run("retryMessageDelivery: a Retry whose settle the bound ends, and whose session replies before that settle is finished", func(t *testing.T) {
		t.Parallel()
		rig := newHeldSendRig(t)
		_, message, _, holder := rig.cutMessageRetry(t, "A message Retry answered after the bound ended its settle", send, left)
		// The reply route's body branch writes the attempt so (answerMessageDelivery); the reply
		// is a message, and the message's own id is one.
		commitReplyUnderTheLock(t, holder, `
			update message_deliveries set reply_id = $3, state = 'sent', error = null
			where message_id = $1 and attempt = $2
		`, message.ID, 2, message.ID)
		awaitBackgroundWrites(t, rig.served)
		requireMessageAttemptReceipt(t, rig.database, message.ID, 2, "sent/")
		if replied := readMessageDelivery(t, rig.database, message.ID, 2); replied.ReplyID == nil || *replied.ReplyID != message.ID {
			t.Errorf("attempt 2 holds the reply %v, want the session's %s", replied.ReplyID, message.ID)
		}
	})

	t.Run("retryCommentMention: a Retry whose settle the bound ends, and whose session replies before that settle is finished", func(t *testing.T) {
		t.Parallel()
		rig := newHeldSendRig(t)
		_, comment, _, holder := rig.cutMentionRetry(t, "A mention Retry answered after the bound ended its settle", left)
		// The reply route's body branch writes the attempt so (replyComment); the reply is a
		// comment, and the comment's own id is one.
		commitReplyUnderTheLock(t, holder, `
			update comment_deliveries set reply_id = $4, state = 'sent', error = null
			where comment_id = $1 and target = $2 and attempt = $3
		`, comment.ID, "session:s1", 2, comment.ID)
		awaitBackgroundWrites(t, rig.served)
		requireCommentAttemptReceipt(t, rig.database, comment.ID, "session:s1", 2, "sent//"+comment.ID+"/s1")
	})

	t.Run("createStoredMessage: a message whose queued publish is cut off at exit, whose session replied, and whose settle the bound ends", func(t *testing.T) {
		t.Parallel()
		rig := newHeldPublishRig(t)
		issue := createTestIssue(t, rig.handler, "SEND", "A queued message whose settle the bound ends")
		response, reply, holder := rig.answerCutReplyRead(t, "the message", messages, issue, left,
			newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+issue+"/messages", queued, "alice"))
		message := requireCreatedMessage(t, response)
		if got := message.Deliveries; len(got) != 1 || got[0].Attempt != 1 || got[0].State != model.DeliveryStateSent ||
			deref(got[0].ReplyID) != reply.ID {
			t.Errorf("the message answered the attempts %+v, want attempt 1 sent with the reply %s", got, reply.ID)
		}
		if receipts := messageDeliveryReceiptRows(t, rig.database, message.ID); len(receipts) != 0 {
			t.Errorf("delivery receipts while the issue's owner lock is held = %#v, want none", receipts)
		}
		if err := holder.Rollback(context.Background()); err != nil {
			t.Fatalf("let go of %s's owner lock: %v", issue, err)
		}
		// The server finishes the read the bound ended once the lock is free.
		awaitBackgroundWrites(t, rig.served)
		requireReplyReceipted(t, rig.database, message.ID, 1, reply.ID, []deliveryReceipt{{Attempt: 1, State: model.DeliveryStateSent}})
	})

	t.Run("retryMessageDelivery: a Retry whose queued publish is cut off at exit, whose session replied, and whose settle the bound ends", func(t *testing.T) {
		t.Parallel()
		rig := newHeldPublishRig(t)
		issue := createTestIssue(t, rig.handler, "SEND", "A queued message Retry whose settle the bound ends")
		// The publisher stores the message's first queued copy, so its first attempt settles queued.
		message := createIssueMessage(t, rig.handler, issue, queued, "alice")
		response, reply, holder := rig.answerCutReplyRead(t, "the message Retry", "POST /api/v1/messages/{id}/deliveries", issue, left,
			newDispatchRequest(t, http.MethodPost, "/api/v1/messages/"+message.ID+"/deliveries", map[string]any{"delivery": "steer"}, "alice"))
		if response.Code != http.StatusCreated {
			t.Fatalf("the message Retry whose settle the bound ended answered status=%d body=%s, want 201 with its attempt", response.Code, response.Body.String())
		}
		attempt := decodeBody[model.MessageDelivery](t, response)
		if attempt.MessageID != message.ID || attempt.Attempt != 2 || attempt.State != model.DeliveryStateSent ||
			deref(attempt.ReplyID) != reply.ID {
			t.Errorf("the message Retry answered %+v, want message %s attempt 2 sent with the reply %s", attempt, message.ID, reply.ID)
		}
		first := deliveryReceipt{Attempt: 1, State: model.DeliveryStateQueued}
		if receipts := messageDeliveryReceiptRows(t, rig.database, message.ID); !slices.Equal(receipts, []deliveryReceipt{first}) {
			t.Errorf("delivery receipts while the issue's owner lock is held = %#v, want only %#v", receipts, first)
		}
		if err := holder.Rollback(context.Background()); err != nil {
			t.Fatalf("let go of %s's owner lock: %v", issue, err)
		}
		// The server finishes the read the bound ended once the lock is free.
		awaitBackgroundWrites(t, rig.served)
		requireReplyReceipted(t, rig.database, message.ID, 2, reply.ID,
			[]deliveryReceipt{first, {Attempt: 2, State: model.DeliveryStateSent}})
	})
}

// heldSendRig is a server whose listener stub holds the one send to a session it is armed for
// until the test lets it go (answerCutSettle), and records every send (sent).
type heldSendRig struct {
	handler  http.Handler
	database *store.Store
	served   *server
	sent     *broadcastListener
	// armed holds the next send to a session, sending is told of it as it reaches the listener,
	// and lock lets it go.
	armed   atomic.Bool
	sending chan struct{}
	lock    func()
}

func newHeldSendRig(t *testing.T) *heldSendRig {
	t.Helper()
	rig := &heldSendRig{sending: make(chan struct{}, 1)}
	locked, lock := heldUntilReleased(t)
	rig.lock = lock
	listener, sent := newBroadcastListener(t, agentSessions, func(_ http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send" && rig.armed.CompareAndSwap(true, false) {
			rig.sending <- struct{}{}
			<-locked
		}
		return false
	})
	rig.sent = sent
	rig.handler, rig.database, _, rig.served = newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL})
	return rig
}

// answerCutSettle serves retry, what on issue, through route alone, its request marked as begun
// the bound less left ago (markedSince), and holds the Retry's send at the listener once its
// attempt has committed. It then takes issue's owner lock and lets the send go, so the Retry's
// settle waits on that lock until the bound ends it, and answers what the Retry is answered while
// the lock is still held, no earlier than the bound (answerWhileTheLockIsHeld), with the
// transaction that holds the lock.
func (rig *heldSendRig) answerCutSettle(
	t *testing.T, what, route, issue string, left time.Duration, retry *http.Request,
) (*httptest.ResponseRecorder, pgx.Tx) {
	t.Helper()
	retries := routeServed(t, rig.served, route, markedSince(docs.WriteRequestBound-left))
	awaitNoSettlementOwed(t, rig.database)
	awaitBackgroundWrites(t, rig.served)

	rig.armed.Store(true)
	responses := make(chan *httptest.ResponseRecorder, 1)
	marking := time.Now()
	serveInBackground(t, retries, retry, responses)
	testwait.Until(t, what+"'s send to reach the listener once its attempt committed", func() (struct{}, bool) {
		select {
		case early := <-responses:
			t.Fatalf("%s was answered %d %s before its send reached the listener", what, early.Code, early.Body.String())
		case <-rig.sending:
			return struct{}{}, true
		default:
		}
		return struct{}{}, false
	})
	holder := holdIssueOwnerLock(t, rig.database, issue)
	rig.lock()
	return answerWhileTheLockIsHeld(t, rig.database, what+"'s settle", responses, marking, left), holder
}

// cutMessageRetry creates an issue titled title holding the message send, serves a Retry of that
// message's delivery whose settle the bound ends (answerCutSettle), and fails t unless the Retry
// is answered 201 with attempt 2 pending. It answers the issue, the message, the attempt the Retry
// was answered and the transaction that holds the issue's owner lock.
func (rig *heldSendRig) cutMessageRetry(
	t *testing.T, title string, send map[string]any, left time.Duration,
) (string, model.Message, model.MessageDelivery, pgx.Tx) {
	t.Helper()
	issue := createTestIssue(t, rig.handler, "SEND", title)
	message := createIssueMessage(t, rig.handler, issue, send, "alice")
	response, holder := rig.answerCutSettle(t, "the message Retry", "POST /api/v1/messages/{id}/deliveries", issue, left,
		newDispatchRequest(t, http.MethodPost, "/api/v1/messages/"+message.ID+"/deliveries", map[string]any{"delivery": "steer"}, "alice"))
	if response.Code != http.StatusCreated {
		t.Fatalf("the message Retry whose settle the bound ended answered status=%d body=%s, want 201 with the pending attempt", response.Code, response.Body.String())
	}
	attempt := decodeBody[model.MessageDelivery](t, response)
	if attempt.MessageID != message.ID || attempt.Attempt != 2 || attempt.State != "pending" {
		t.Errorf("the message Retry answered %+v, want message %s attempt 2 pending", attempt, message.ID)
	}
	return issue, message, attempt, holder
}

// cutMentionRetry creates an issue titled title holding a comment that mentions session:s1, whose
// delivery has settled, serves a Retry of that mention whose settle the bound ends
// (answerCutSettle), and fails t unless the Retry is answered 201 with attempt 2 of session:s1
// pending. It answers the issue, the comment, the attempt the Retry was answered and the
// transaction that holds the issue's owner lock.
func (rig *heldSendRig) cutMentionRetry(
	t *testing.T, title string, left time.Duration,
) (string, mentionedCommentRead, model.CommentDelivery, pgx.Tx) {
	t.Helper()
	issue := createTestIssue(t, rig.handler, "SEND", title)
	comment := decodeMentionedComment(t, postMentionedComment(t, rig.handler, issue, map[string]any{
		"body": "@s1 look", "delivery": "steer", "mentions": []map[string]string{{"target": "session:s1"}},
	}))
	settledCommentDeliveries(t, rig.database, comment.ID)
	response, holder := rig.answerCutSettle(t, "the comment mention Retry", "POST /api/v1/comments/{id}/deliveries", issue, left,
		newDispatchRequest(t, http.MethodPost, "/api/v1/comments/"+comment.ID+"/deliveries", map[string]any{
			"target": "session:s1", "delivery": "steer",
		}, "alice"))
	if response.Code != http.StatusCreated {
		t.Fatalf("the mention Retry whose settle the bound ended answered status=%d body=%s, want 201 with the pending attempt", response.Code, response.Body.String())
	}
	attempt := decodeBody[model.CommentDelivery](t, response)
	if attempt.CommentID != comment.ID || attempt.Target != "session:s1" || attempt.Attempt != 2 || attempt.State != "pending" {
		t.Errorf("the mention Retry answered %+v, want comment %s target session:s1 attempt 2 pending", attempt, comment.ID)
	}
	return issue, comment, attempt, holder
}

// heldPublishRig is a server whose sends to session:ghost find no live session, so Dispatch
// queues each itself (queueForUnknownSession), and whose publisher stores every queued copy but
// the one it is armed for: that one it hands the test (publishing) and holds until the test lets
// it go (release), then answers cut off at the exit deadline (errQueuedPublishWaitAtExit).
type heldPublishRig struct {
	handler    http.Handler
	database   *store.Store
	served     *server
	armed      atomic.Bool
	publishing chan contracts.Envelope
	release    func()
}

func newHeldPublishRig(t *testing.T) *heldPublishRig {
	t.Helper()
	rig := &heldPublishRig{publishing: make(chan contracts.Envelope, 1)}
	released, release := heldUntilReleased(t)
	rig.release = release
	listener := stoppedAndLive(t)
	rig.handler, rig.database, _, rig.served = newRegisteredTestServer(t, testServerOptions{
		envoyURL: listener.url, clock: clocktest.Held(), takeoverWindow: takeoverFirstBackoff / 2,
		agentPublisher: agentPublisherFunc(func(_ context.Context, envelope contracts.Envelope) (bool, error) {
			if !rig.armed.CompareAndSwap(true, false) {
				return false, nil
			}
			rig.publishing <- envelope
			<-released
			return false, fmt.Errorf("queue publish: %w", errQueuedPublishWaitAtExit)
		}),
	})
	return rig
}

// answerCutReplyRead serves request, what on issue, through route alone, its request marked as
// begun the bound less left ago (markedSince), and holds its queued publish. While the publish is
// held the session replies to the attempt it carries, through the reply route, and the test takes
// issue's owner lock; then it lets the publish go cut off at exit, so the send reads the attempt
// the reply changed under that lock and waits on it until the bound ends that read. It answers
// what the request is answered while the lock is still held, no earlier than the bound
// (answerWhileTheLockIsHeld), the session's reply and the transaction that holds the lock.
func (rig *heldPublishRig) answerCutReplyRead(
	t *testing.T, what, route, issue string, left time.Duration, request *http.Request,
) (*httptest.ResponseRecorder, model.Message, pgx.Tx) {
	t.Helper()
	served := routeServed(t, rig.served, route, markedSince(docs.WriteRequestBound-left))
	awaitNoSettlementOwed(t, rig.database)
	awaitBackgroundWrites(t, rig.served)

	rig.armed.Store(true)
	responses := make(chan *httptest.ResponseRecorder, 1)
	marking := time.Now()
	serveInBackground(t, served, request, responses)
	envelope := testwait.Until(t, what+"'s queued publish to reach the publisher", func() (contracts.Envelope, bool) {
		select {
		case early := <-responses:
			t.Fatalf("%s was answered %d %s before its queued publish reached the publisher", what, early.Code, early.Body.String())
		case envelope := <-rig.publishing:
			return envelope, true
		default:
		}
		return contracts.Envelope{}, false
	})
	frame := decodeDeliveryFrame(t, map[string]any{"payload": envelope.Payload})
	reply := requireCreatedMessage(t, bearerRequest(t, rig.handler, http.MethodPost, "/api/v1/messages/"+frame.Event.Payload.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "ghost"}, "attempt": frame.Delivery.Attempt, "body": "Already on it.",
	}))
	holder := holdIssueOwnerLock(t, rig.database, issue)
	rig.release()
	return answerWhileTheLockIsHeld(t, rig.database, what+"'s read of the replied attempt", responses, marking, left), reply, holder
}

// serveInBackground serves request on handler from a goroutine of its own, on a context of the
// test's that only the test's end cancels, and puts the answer on responses.
func serveInBackground(t *testing.T, handler http.Handler, request *http.Request, responses chan<- *httptest.ResponseRecorder) {
	t.Helper()
	request = request.WithContext(t.Context())
	go func() {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		responses <- recorder
	}()
}

// holdIssueOwnerLock opens a transaction that holds issue's owner lock, as another writer of the
// issue holds it, and rolls it back when the test ends if the test has not.
func holdIssueOwnerLock(t *testing.T, database *store.Store, issue string) pgx.Tx {
	t.Helper()
	holder, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("open the transaction holding %s's owner lock: %v", issue, err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if err := store.LockOwner(context.Background(), holder, store.IssueOwner(issue)); err != nil {
		t.Fatalf("hold %s's owner lock: %v", issue, err)
	}
	return holder
}

// answerWhileTheLockIsHeld waits for what, a call on responses, to wait on an owner lock the test
// holds, and answers what it is answered while the lock is still held, failing t unless that
// answer comes no earlier than left after marking, when the request's write-request bound passed.
func answerWhileTheLockIsHeld(
	t *testing.T, database *store.Store, what string, responses <-chan *httptest.ResponseRecorder, marking time.Time, left time.Duration,
) *httptest.ResponseRecorder {
	t.Helper()
	if early, answered, _ := storetest.AwaitOwnerLockWaiter(t, database, what, responses); answered {
		t.Fatalf("%s was answered %d %s before it waited on the issue's owner lock", what, early.Code, early.Body.String())
	}
	response := testwait.Receive(t, what+"'s answer while the issue's owner lock is still held", responses)
	if since := time.Since(marking); since < left {
		t.Fatalf("%s was answered %s after its request was marked, before the %s of its write-request bound left then: something other than that bound ended its wait", what, since, left)
	}
	return response
}

// requireStoredWithItsAttemptPending fails t unless response is the 201 of one message stored on
// issue, answered with its one attempt pending as the store holds it, and answers that message.
func requireStoredWithItsAttemptPending(
	t *testing.T, what string, response *httptest.ResponseRecorder, database *store.Store, issue string,
) model.Message {
	t.Helper()
	if response.Code != http.StatusCreated {
		t.Fatalf("%s answered status=%d body=%s, want 201 with the message it stored", what, response.Code, response.Body.String())
	}
	message := decodeBody[model.Message](t, response)
	if len(message.Deliveries) != 1 || message.Deliveries[0].Attempt != 1 || message.Deliveries[0].State != "pending" {
		t.Errorf("%s answered the attempts %+v, want attempt 1 pending", what, message.Deliveries)
	}
	requireOneMessageWithAttemptPending(t, database, issue, message.ID)
	return message
}

// requireOneMessageWithAttemptPending fails t unless issue holds one message, id, whose one
// delivery attempt is pending.
func requireOneMessageWithAttemptPending(t *testing.T, database *store.Store, issue, id string) {
	t.Helper()
	requireIssueMessageAttempts(t, database, issue, []string{id + " 1 pending"})
}

// requireIssueMessageAttempts fails t unless issue holds exactly the listed message-and-attempt
// rows ("<message id> <attempt> <state>").
func requireIssueMessageAttempts(t *testing.T, database *store.Store, issue string, want []string) {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select m.id::text || ' ' || coalesce(d.attempt::text || ' ' || d.state, 'no attempt')
		from messages m left join message_deliveries d on d.message_id = m.id
		where m.issue_key = $1 order by m.id, d.attempt
	`, issue)
	if err != nil {
		t.Fatalf("read %s's messages: %v", issue, err)
	}
	stored, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read %s's messages: %v", issue, err)
	}
	if !slices.Equal(stored, want) {
		t.Errorf("%s stores the messages and attempts %q, want %q", issue, stored, want)
	}
}

// requireIssueCommentAttempts fails t unless issue holds exactly the listed comment-and-attempt
// rows ("<comment id> <target> <attempt> <state>").
func requireIssueCommentAttempts(t *testing.T, database *store.Store, issue string, want []string) {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select c.id::text || ' ' || coalesce(d.target || ' ' || d.attempt::text || ' ' || d.state, 'no attempt')
		from comments c left join comment_deliveries d on d.comment_id = c.id
		where c.issue_key = $1 order by c.id, d.target, d.attempt
	`, issue)
	if err != nil {
		t.Fatalf("read %s's comment attempts: %v", issue, err)
	}
	stored, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read %s's comment attempts: %v", issue, err)
	}
	if !slices.Equal(stored, want) {
		t.Errorf("%s stores the comments and attempts %q, want %q", issue, stored, want)
	}
}

// requireMessageAttemptReceipt fails t unless attempt of message reads want (messageAttemptRow)
// and carries exactly one message.delivery receipt, which reads as the row does.
func requireMessageAttemptReceipt(t *testing.T, database *store.Store, message string, attempt int, want string) {
	t.Helper()
	if row, receipts := messageAttemptRow(t, database, message, attempt), messageDeliveryReceipts(t, database, message, attempt); row != want || receipts != row {
		t.Errorf("attempt %d of %s reads %q with the receipts %q, want %q with that one receipt", attempt, message, row, receipts, want)
	}
}

// requireCommentAttemptReceipt fails t unless attempt of comment's mention of target reads want
// (commentAttemptRow) and carries exactly one comment.delivery receipt, which reads as the row
// does.
func requireCommentAttemptReceipt(t *testing.T, database *store.Store, comment, target string, attempt int, want string) {
	t.Helper()
	if row, receipts := commentAttemptRow(t, database, comment, target, attempt), commentDeliveryReceipts(t, database, comment, target, attempt); row != want || receipts != row {
		t.Errorf("attempt %d of %s for %s reads %q with the receipts %q, want %q with that one receipt", attempt, comment, target, row, receipts, want)
	}
}

// commitReplyUnderTheLock writes the session's reply to an attempt with reply, the statement a
// reply route's body branch writes it with, in holder, the transaction that holds the issue's
// owner lock, and commits it. The settle the server finishes in the background takes that lock
// before it reads the attempt, so the reply commits after the bound ended the settle and before
// the settle reads the row, whichever of the two goroutines runs first.
func commitReplyUnderTheLock(t *testing.T, holder pgx.Tx, reply string, args ...any) {
	t.Helper()
	if _, err := holder.Exec(context.Background(), reply, args...); err != nil {
		t.Fatalf("write the session's reply under the issue's owner lock: %v", err)
	}
	if err := holder.Commit(context.Background()); err != nil {
		t.Fatalf("commit the session's reply: %v", err)
	}
}

// requireReplyReceipted fails t unless attempt of message is sent and holds reply, the session's,
// and message carries exactly the message.delivery receipts want, in order.
func requireReplyReceipted(t *testing.T, database *store.Store, message string, attempt int, reply string, want []deliveryReceipt) {
	t.Helper()
	if receipts := messageDeliveryReceiptRows(t, database, message); !slices.Equal(receipts, want) {
		t.Errorf("delivery receipts of %s = %#v, want exactly %#v", message, receipts, want)
	}
	if replied := readMessageDelivery(t, database, message, attempt); replied.State != model.DeliveryStateSent || deref(replied.ReplyID) != reply {
		t.Errorf("attempt %d of %s is %s with the reply %q, want sent with the session's %s", attempt, message, replied.State, deref(replied.ReplyID), reply)
	}
}

// requireRefusedWithNothingChanged sends request on handler with issue's owner lock held from
// before it, and fails t unless it is answered 503 DOC_SERVICE_UNAVAILABLE while the lock is
// still held, no earlier than its write-request bound, and leaves the database as it was.
func requireRefusedWithNothingChanged(
	t *testing.T, database *store.Store, served *server, issue string, handler http.Handler, what string, left time.Duration,
	request *http.Request,
) {
	t.Helper()
	awaitNoSettlementOwed(t, database)
	awaitBackgroundWrites(t, served)
	before := databaseFingerprint(t, database)
	holder := holdIssueOwnerLock(t, database, issue)
	responses := make(chan *httptest.ResponseRecorder, 1)
	marking := time.Now()
	serveInBackground(t, handler, request, responses)
	response := answerWhileTheLockIsHeld(t, database, what, responses, marking, left)
	requireDocServiceUnavailable(t, what+" that waited on the issue's owner lock past its write-request bound", response)
	if err := holder.Rollback(context.Background()); err != nil {
		t.Fatalf("let go of %s's owner lock: %v", issue, err)
	}
	awaitBackgroundWrites(t, served)
	assertUnchanged(t, what, before, databaseFingerprint(t, database))
}
