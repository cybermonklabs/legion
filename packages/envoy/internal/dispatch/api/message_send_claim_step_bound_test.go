package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A bound of the server's that ends any step a Retry's sender takes after its attempt committed,
// not only its settle, is answered with what was stored, and the server's background work finishes
// what that step left (finishCutSettle): it gives back this sender's claim where the attempt is
// still pending under it, and otherwise appends the receipt a reply left owed
// (giveBackMessageDelivery, giveBackCommentDelivery). The delivery sweep owes only a pending
// attempt, so nothing else appends that receipt: without the hand-off, an attempt the session
// answered meanwhile would keep its reply and never carry its receipt.
//
// Each row is one such step. The Retry is held at the call that comes before that step - the
// try's send, the resolution's lookup, the copy rule or the queued publish - once its attempt has
// committed; there the session's reply to the attempt commits, and the test takes every slot of the
// server's write limit, so the step's transaction is refused at its begin (errWriteLimitFull) once
// the test lets the call go. The Retry is answered 201 with the attempt as stored, holding the
// reply, while every slot is still held, and the attempt carries the receipt that reply left owed,
// exactly once, after the test gives the slots back.
func TestASendTheBoundEndsAfterItsWriteCommittedIsAnsweredWithWhatWasStoredAtEveryClaimStep(t *testing.T) {
	t.Parallel()
	send := map[string]any{"body": "Status?", "target": "session:s1", "delivery": "steer"}
	toRole := map[string]any{"body": "Who is reviewing?", "target": "role:reviewer", "delivery": "steer"}
	// A session no store of the listener's holds, so Dispatch queues the message itself
	// (queueForUnknownSession).
	queued := map[string]any{"body": "Can you pick up the deploy?", "target": "session:ghost", "delivery": "steer"}
	sends := func(r *http.Request) bool { return r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send" }
	// A listener being replaced, as a gateway in front of it answers: a take-over's failure, which
	// a later try can outlast (retryableDeliveryFailure).
	takeover := answerWith(http.StatusBadGateway, `{"error":"the listener is being replaced"}`)
	// The listener's refusal of a send for a role no session holds live, which kept nothing
	// (dispatchenvoy.ErrRoleNotKept).
	roleNotKept := answerWith(http.StatusNotFound, `{"code":"role_not_kept","error":"role reviewer has no live holder, and nothing was kept"}`)
	for _, row := range []struct {
		name string
		// server is the row's server, whose listener stub or publisher holds the call the rig is
		// armed for (claimStepRig.held).
		server func(*testing.T, *claimStepRig) testServerOptions
		// copyRule holds the mention's send at its copy rule instead (afterMentionCopyRule).
		copyRule bool
		// cut stores the row's message or comment and serves the Retry its step cuts.
		cut func(*testing.T, *claimStepRig)
	}{
		{
			// The take-over window outlasts the backoff, so the try's failure is followed by a
			// renew (takeoverRetry.again).
			name:   "renewMessageDeliveryClaim: the renew after a try a listener take-over failed",
			server: claimStepListener(time.Hour, sends, takeover),
			cut:    messageRetry(send),
		},
		{
			name:   "awaitRoleHolder: the give-back of the claim after a send for a role no session holds live",
			server: claimStepListener(0, sends, roleNotKept),
			cut:    messageRetry(toRole),
		},
		{
			// The send's own 404 says no store of the listener's holds the session, so Dispatch
			// queues the message itself; the take-over window is shorter than the backoff, so that
			// failure is the last try's.
			name: "holdMessageDeliveryClaim: the re-check of the claim before Dispatch queues its copy",
			server: claimStepListener(takeoverFirstBackoff/2, sends,
				answerWith(http.StatusNotFound, `{"error":"no live session s1"}`)),
			cut: messageRetry(send),
		},
		{
			// Every slot is taken while the queued publish is held, so the give-back's release is
			// what finds them held.
			name:   "releaseMessageDeliveryClaim: the give-back of the claim after the queued copy's exit cutoff",
			server: heldPublishServer,
			cut:    messageRetry(queued),
		},
		{
			// The Retry resumes an attempt whose sender died after its send, and the session that
			// send reached answers it while the Retry rechecks the session pinned to it.
			name: "recordCommentDeliveryResolution: the record of the resolution before the first try",
			server: claimStepListener(0, func(r *http.Request) bool {
				return r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1"
			}, nil),
			cut: mentionRetry("session:s1", true),
		},
		{
			name:     "holdCommentDeliveryClaim: the re-check of the claim before a try",
			server:   claimStepListener(0, nil, nil),
			copyRule: true,
			cut:      mentionRetry("session:s1", true),
		},
		{
			name:   "recordCommentDeliveryResolution: the renew after a try a listener take-over failed",
			server: claimStepListener(time.Hour, sends, takeover),
			cut:    mentionRetry("session:s1", false),
		},
		{
			name:   "awaitMentionRoleHolder: the give-back of the claim after a send for a role no session holds live",
			server: claimStepListener(0, sends, roleNotKept),
			cut:    mentionRetry("role:reviewer", false),
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := &claimStepRig{reached: make(chan struct{}, 1)}
			rig.released, rig.release = heldUntilReleased(t)
			rig.handler, rig.database, _, rig.served = newRegisteredTestServer(t, row.server(t, rig))
			if row.copyRule {
				rig.served.afterMentionCopyRule = func() { rig.held() }
			}
			row.cut(t, rig)
		})
	}
}

// claimStepRig is a server that holds the one call it is armed for - a listener call, the queued
// publish or a mention's copy rule (held) - until the test lets it go (cutStep).
type claimStepRig struct {
	handler  http.Handler
	database *store.Store
	served   *server
	armed    atomic.Bool
	reached  chan struct{}
	released <-chan struct{}
	release  func()
}

// held reports whether the rig was armed for this call and, when it was, tells the test the call
// was reached and holds it until the test lets it go.
func (rig *claimStepRig) held() bool {
	if !rig.armed.CompareAndSwap(true, false) {
		return false
	}
	rig.reached <- struct{}{}
	<-rig.released
	return true
}

// cutStep serves request, what, through route alone, its request marked as begun past the
// server's bound on a wait for a write slot (docs.WriteWaitBound, markedSince), so a transaction
// of it that finds every slot held is refused at once (errWriteLimitFull) while its write-request
// bound is still ahead. It arms the rig and waits for the request to reach the held call, which
// comes once its attempt has committed; there reply commits the session's reply to that attempt
// and the test takes every slot of the server's write limit (holdEveryWriteSlot). It then lets the
// call go, so the step after it is refused at its begin, and answers what the request is answered
// while every slot is still held, with what gives the slots back.
func (rig *claimStepRig) cutStep(
	t *testing.T, what, route string, request *http.Request, reply func(),
) (*httptest.ResponseRecorder, func()) {
	t.Helper()
	served := routeServed(t, rig.served, route, markedSince(docs.WriteWaitBound+time.Second))
	awaitNoSettlementOwed(t, rig.database)
	awaitBackgroundWrites(t, rig.served)

	rig.armed.Store(true)
	responses := make(chan *httptest.ResponseRecorder, 1)
	serveInBackground(t, served, request, responses)
	testwait.Until(t, what+" to reach the held call once its attempt committed", func() (struct{}, bool) {
		select {
		case early := <-responses:
			t.Fatalf("%s was answered %d %s before it reached the held call", what, early.Code, early.Body.String())
		case <-rig.reached:
			return struct{}{}, true
		default:
		}
		return struct{}{}, false
	})
	reply()
	freeSlots := holdEveryWriteSlot(t, rig.served)
	rig.release()
	return testwait.Receive(t, what+"'s answer while every write slot is held", responses), freeSlots
}

// holdEveryWriteSlot takes every slot of served's write limit once no transaction holds one, and
// answers what gives them back, which the test's end runs too.
func holdEveryWriteSlot(t *testing.T, served *server) func() {
	t.Helper()
	slots := served.writes.semaphore()
	testwait.Until(t, "every slot of the write limit to be free", func() (struct{}, bool) {
		return struct{}{}, slots.TryAcquire(apiWriteLimit)
	})
	free := sync.OnceFunc(func() { slots.Release(apiWriteLimit) })
	testcleanup.Add(t, free)
	return free
}

// claimStepListener is a row's server whose listener stub serves agentSessions and the role
// reviewer, held by s1, and holds the one call holds matches (none where holds is nil) while the
// rig is armed: once the test lets it go, answer answers it, or the stub does where answer is nil.
// window is the server's take-over window (testServerOptions.takeoverWindow), zero for the tests'.
func claimStepListener(
	window time.Duration, holds func(*http.Request) bool, answer func(http.ResponseWriter),
) func(*testing.T, *claimStepRig) testServerOptions {
	return func(t *testing.T, rig *claimStepRig) testServerOptions {
		listener, _ := newBroadcastListener(t, agentSessions, func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method == http.MethodGet && r.URL.Path == "/v1/roles/reviewer" {
				_, _ = w.Write([]byte(`{"role":"reviewer","holder":"s1","title":"planner","capabilities":["aside","btw","steer"]}`))
				return true
			}
			if holds == nil || !holds(r) || !rig.held() || answer == nil {
				return false
			}
			answer(w)
			return true
		})
		return testServerOptions{envoyURL: listener.URL, takeoverWindow: window}
	}
}

// answerWith answers a held listener call status with body.
func answerWith(status int, body string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
}

// heldPublishServer is a row's server whose sends to session:ghost find no live session, so
// Dispatch queues each itself (queueForUnknownSession), and whose publisher stores every queued
// copy but the one the rig is armed for: that one it holds until the test lets it go, then answers
// cut off at the exit deadline (errQueuedPublishWaitAtExit), as heldPublishRig's does.
func heldPublishServer(t *testing.T, rig *claimStepRig) testServerOptions {
	listener := stoppedAndLive(t)
	return testServerOptions{
		envoyURL: listener.url, clock: clocktest.Held(), takeoverWindow: takeoverFirstBackoff / 2,
		agentPublisher: agentPublisherFunc(func(context.Context, contracts.Envelope) (bool, error) {
			if !rig.held() {
				return false, nil
			}
			return false, fmt.Errorf("queue publish: %w", errQueuedPublishWaitAtExit)
		}),
	}
}

// messageRetry is a row's cut of a Retry of the delivery of a message of send: it stores the
// message on an issue, whose first attempt settles, and serves the Retry cut at the row's step
// (cutStep), the session replying to attempt 2 while the call before that step is held. It fails
// t unless the Retry is answered 201 with attempt 2 as stored, holding that reply, and attempt 2
// carries no receipt while every write slot is held and, once they are free, exactly one, which
// reads as the row does.
func messageRetry(send map[string]any) func(*testing.T, *claimStepRig) {
	return func(t *testing.T, rig *claimStepRig) {
		issue := createTestIssue(t, rig.handler, "SEND", "A message Retry the bound ends after its attempt committed")
		message := createIssueMessage(t, rig.handler, issue, send, "alice")
		response, freeSlots := rig.cutStep(t, "the message Retry", "POST /api/v1/messages/{id}/deliveries",
			newDispatchRequest(t, http.MethodPost, "/api/v1/messages/"+message.ID+"/deliveries", map[string]any{"delivery": "steer"}, "alice"),
			func() {
				// The reply route's body branch writes the attempt so (answerMessageDelivery); the
				// reply is a message, and the message's own id is one.
				commitSessionReply(t, rig.database, `
					update message_deliveries set reply_id = $3, state = 'sent', error = null
					where message_id = $1 and attempt = $2
				`, message.ID, 2, message.ID)
			})
		if response.Code != http.StatusCreated {
			t.Fatalf("the message Retry answered status=%d body=%s, want 201 with attempt 2 as stored", response.Code, response.Body.String())
		}
		answered := decodeBody[model.MessageDelivery](t, response)
		stored := readMessageDelivery(t, rig.database, message.ID, 2)
		if answered.MessageID != message.ID || answered.Attempt != 2 || answered.State != stored.State ||
			deref(answered.ReplyID) != deref(stored.ReplyID) || deref(stored.ReplyID) != message.ID {
			t.Errorf("the message Retry answered %+v, want attempt 2 as stored, %+v, holding the session's reply %s", answered, stored, message.ID)
		}
		if receipts := messageDeliveryReceipts(t, rig.database, message.ID, 2); receipts != "" {
			t.Errorf("attempt 2 of %s carries the receipts %q while every write slot is held, want none", message.ID, receipts)
		}
		freeSlots()
		awaitBackgroundWrites(t, rig.served)
		requireMessageAttemptReceipt(t, rig.database, message.ID, 2, "sent/")
	}
}

// mentionRetry is a row's cut of a Retry of a comment's mention of target: it stores the comment
// on an issue, whose first attempt settles, and serves the Retry cut at the row's step (cutStep),
// the session replying to attempt 2 while the call before that step is held. Where stranded is
// set, a sender before the Retry claimed attempt 2, named session s1, sent the frame and died
// before its settle, so the Retry takes that attempt over and the reply answers the frame that
// sender sent; otherwise the Retry opens attempt 2 and the reply answers its own try. It fails t
// unless the Retry is answered 201 with attempt 2 as stored, holding that reply, and attempt 2
// carries no receipt while every write slot is held and, once they are free, exactly one, which
// reads as the row does.
func mentionRetry(target string, stranded bool) func(*testing.T, *claimStepRig) {
	return func(t *testing.T, rig *claimStepRig) {
		issue := createTestIssue(t, rig.handler, "SEND", "A mention Retry the bound ends after its attempt committed")
		comment := decodeMentionedComment(t, postMentionedComment(t, rig.handler, issue, map[string]any{
			"body": "Please look.", "delivery": "steer", "mentions": []map[string]string{{"target": target}},
		}))
		settledCommentDeliveries(t, rig.database, comment.ID)
		if stranded {
			// Its claim lapsed (model.DeliveryClaimLapse), so the Retry takes the attempt
			// (claimCommentDeliveryAttempt).
			if _, err := rig.database.Pool.Exec(context.Background(), `
				insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at)
				values ($1, $2, 2, 'steer', 's1', 'pending', now() - interval '5 minutes')
			`, comment.ID, target); err != nil {
				t.Fatalf("strand attempt 2: %v", err)
			}
		}
		response, freeSlots := rig.cutStep(t, "the comment mention Retry", "POST /api/v1/comments/{id}/deliveries",
			newDispatchRequest(t, http.MethodPost, "/api/v1/comments/"+comment.ID+"/deliveries", map[string]any{
				"target": target, "delivery": "steer",
			}, "alice"),
			func() {
				// The reply route's body branch writes the attempt so (replyComment); the reply is
				// a comment, and the comment's own id is one.
				commitSessionReply(t, rig.database, `
					update comment_deliveries set reply_id = $4, state = 'sent', error = null
					where comment_id = $1 and target = $2 and attempt = $3
				`, comment.ID, target, 2, comment.ID)
			})
		if response.Code != http.StatusCreated {
			t.Fatalf("the comment mention Retry answered status=%d body=%s, want 201 with attempt 2 as stored", response.Code, response.Body.String())
		}
		answered := decodeBody[model.CommentDelivery](t, response)
		stored, err := loadCommentDelivery(context.Background(), rig.database.Pool, comment.ID, target, 2)
		if err != nil {
			t.Fatalf("read stored comment attempt 2: %v", err)
		}
		if answered.CommentID != comment.ID || answered.Target != target || answered.Attempt != 2 || answered.State != stored.State ||
			deref(answered.ReplyID) != deref(stored.ReplyID) || deref(stored.ReplyID) != comment.ID {
			t.Errorf("the comment mention Retry answered %+v, want attempt 2 as stored, %+v, holding the session's reply %s", answered, stored, comment.ID)
		}
		if receipts := commentDeliveryReceipts(t, rig.database, comment.ID, target, 2); receipts != "" {
			t.Errorf("attempt 2 of %s for %s carries the receipts %q while every write slot is held, want none", comment.ID, target, receipts)
		}
		freeSlots()
		awaitBackgroundWrites(t, rig.served)
		requireCommentAttemptReceipt(t, rig.database, comment.ID, target, 2, "sent//"+comment.ID+"/s1")
	}
}

// commitSessionReply writes the session's reply to an attempt with reply, the statement a reply
// route's body branch writes it with, through the pool on the test's own context, which carries no
// write limiter, so it takes no slot of the server's write limit.
func commitSessionReply(t *testing.T, database *store.Store, reply string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), reply, args...); err != nil {
		t.Fatalf("write the session's reply: %v", err)
	}
}
