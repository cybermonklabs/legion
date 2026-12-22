package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// roleMentionRegistry is the listener state a role-mention retry test moves between requests:
// who holds the role, whether the session an attempt is pinned to is still live, and what the
// listener has answered (roleMentionSeen). mu guards each of them, since the test moves and reads
// them (update, seen) while a request the stand-in serves may still be running.
type roleMentionRegistry struct {
	mu     sync.Mutex
	holder string
	s1Live bool
	roleMentionSeen
	// calls counts the requests the listener is serving, so a test whose server runs on a fake
	// clock (listenerCalls.on) moves that clock through a retry's backoffs only while no call is
	// on its way (stepListenerWaits).
	calls listenerCalls
}

// roleMentionSeen is what the role-mention listener has answered: how many role lookups and how
// many per-session reads, and every send it accepted.
type roleMentionSeen struct {
	lookups, sessionReads int
	sent                  []map[string]any
}

// update moves the registry under its lock, for the requests the test makes next.
func (r *roleMentionRegistry) update(move func(*roleMentionRegistry)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	move(r)
}

// seen reads what the listener has answered under the registry's lock.
func (r *roleMentionRegistry) seen() roleMentionSeen {
	r.mu.Lock()
	defer r.mu.Unlock()
	seen := r.roleMentionSeen
	seen.sent = slices.Clone(seen.sent)
	return seen
}

// roleMentionListener is the Envoy listener the role-mention retry tests run against: it
// resolves reviewer to the registry's holder, answers for s1 - the per-session read a pin
// recheck makes, and the live list every other reader takes - only while the registry says it
// is live, and records each send.
func roleMentionListener(t *testing.T, registry *roleMentionRegistry) *httptest.Server {
	t.Helper()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer registry.calls.took()()
		registry.mu.Lock()
		holder, s1Live := registry.holder, registry.s1Live
		registry.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/roles/reviewer":
			registry.update(func(state *roleMentionRegistry) { state.lookups++ })
			_ = json.NewEncoder(w).Encode(map[string]any{
				"role": "reviewer", "holder": holder, "title": "reviewer", "capabilities": []string{"steer"},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			registry.update(func(state *roleMentionRegistry) { state.sessionReads++ })
			if !s1Live {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":"no live session s1"}`))
				return
			}
			_, _ = w.Write([]byte(`{"session_id":"s1","title":"planner","capabilities":["steer"]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			if !s1Live {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			_, _ = w.Write([]byte(`[{"session_id":"s1","title":"planner","capabilities":["steer"]}]`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var request map[string]any
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode role mention send: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			registry.update(func(state *roleMentionRegistry) { state.sent = append(state.sent, request) })
			_, _ = w.Write([]byte(`{"event_id":"mention-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	testcleanup.Add(t, listener.Close)
	return listener
}

// A Retry of a pending role mention keeps the holder its create-time resolution pinned: the
// Retry resumes the attempt and commits its delivery intent, and the relay rechecks that pinned
// session alone when it sends (mentionResolutionFor) - never the role again, so a holder that
// changed meanwhile is not sent the comment. The relay's outcome is read off the settled row:
// the Retry answers the attempt pending where the relay had not settled it within the request's
// second (spec R5, dispatch://INFRA-7343).
func TestPendingRoleMentionRetryKeepsTheCreateTimeHolder(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	registry := &roleMentionRegistry{holder: "s1", s1Live: true}
	registry.calls.on(fake)
	listener := roleMentionListener(t, registry)
	handler, database := newTargetedMessageHandlerOn(t, listener.URL, fake)
	issue := createInteractionIssue(t, handler, "TEST", "Pending role mention", "before")
	patched := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"route": "role:reviewer"}, "alice")
	if patched.Code != http.StatusOK {
		t.Fatalf("set reviewer route: status=%d body=%s", patched.Code, patched.Body.String())
	}
	comment := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Keep this holder.", "mentions": []map[string]any{{"target": "role:reviewer"}},
	}))
	settledCommentDeliveriesOn(t, database, comment.ID, fake, &registry.calls)
	restorePending := func() {
		t.Helper()
		if _, err := database.Pool.Exec(context.Background(), `
			update comment_deliveries set state = 'pending', envelope_id = null, error = null, claimed_at = null
			where comment_id = $1 and target = 'role:reviewer' and attempt = 1
		`, comment.ID); err != nil {
			t.Fatalf("restore the pending role delivery: %v", err)
		}
		strandIntentsForARetry(t, database, comment.ID)
	}
	retry := func() {
		t.Helper()
		answered := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/deliveries", map[string]any{
			"delivery": "steer",
		}, "alice")
		if answered.Code != http.StatusCreated {
			t.Fatalf("retry the pending role mention: status=%d body=%s", answered.Code, answered.Body.String())
		}
		wakeTheRelay(t, database)
	}

	registry.update(func(state *roleMentionRegistry) { state.holder, state.sent, state.sessionReads = "s2", nil, 0 })
	restorePending()
	retry()
	settled := settledCommentDeliveriesOn(t, database, comment.ID, fake, &registry.calls)
	if attempt := settled[0]; attempt.Attempt != 1 || attempt.SessionID == nil || *attempt.SessionID != "s1" ||
		attempt.State != "sent" {
		t.Fatalf("pending role retry attempt = %#v, want original-holder attempt 1", attempt)
	}
	if seen := registry.seen(); seen.lookups != 1 || seen.sessionReads != 1 || len(seen.sent) != 1 ||
		seen.sent[0]["target_session"] != "s1" {
		t.Fatalf("pending role retry = lookups:%d session reads:%d sends:%#v, want the pin rechecked once, no role re-resolution and no s2 delivery",
			seen.lookups, seen.sessionReads, seen.sent)
	}

	registry.update(func(state *roleMentionRegistry) { state.s1Live, state.sent, state.sessionReads = false, nil, 0 })
	restorePending()
	retry()
	// "no live session" is what a listener take-over answers too, so the relay rechecks the pin
	// on every try of the take-over window before it settles; each read is of s1 itself, and the
	// wait moves the fake through each window the stand-in holds a call for.
	settled = settledCommentDeliveriesOn(t, database, comment.ID, fake, &registry.calls)
	if attempt := settled[0]; attempt.Attempt != 1 || attempt.SessionID == nil || *attempt.SessionID != "s1" ||
		attempt.State != "failed" || attempt.Error == nil || *attempt.Error != contracts.NoLiveSession+" s1" {
		t.Fatalf("absent original holder retry = %#v, want the pin kept on a failed no-live-session attempt", attempt)
	}
	if seen := registry.seen(); seen.lookups != 1 || seen.sessionReads < 1 || len(seen.sent) != 0 {
		t.Fatalf("absent original holder retry = lookups:%d session reads:%d sends:%#v, want the pin rechecked on each try, no role re-resolution and no send attempt",
			seen.lookups, seen.sessionReads, seen.sent)
	}
}

// TestStrandedAttemptRetriedDuringAListenerOutageKeepsThePinAndAcceptsTheReply: a stranded
// attempt already pinned to its recipient is retried while the listener cannot answer whether
// that recipient still lives, so the recheck behind the retry fails.
// recordCommentIntentResolution must not un-name the session holding the frame just because
// the recheck came back empty - that recheck can only report the same session or nothing, and
// the listener being unreachable is the outage LEGION-244 exists to survive. Overwriting the
// row's session_id unconditionally with the recheck's result would lock the recipient out of the
// reply for the life of the comment, not merely until the next retry: a retry only resumes a
// still-"pending" attempt, and this one settles "failed" right here.
//
// The recheck's 502 is a listener outage's answer, which the retry tries again through the
// take-over window before it settles: the server runs on a fake clock the test moves through each
// backoff of that window while the retry runs (answerWhileCallsAreHeld), and the stand-in counts
// every call it serves, so no move cuts one short. Every other request is answered at once, with
// the fake standing still.
func TestStrandedAttemptRetriedDuringAListenerOutageKeepsThePinAndAcceptsTheReply(t *testing.T) {
	t.Parallel()
	var registryUnavailable atomic.Bool
	clock := clocktest.New(time.Now())
	var calls listenerCalls
	calls.on(clock)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer calls.took()()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			if registryUnavailable.Load() {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			_, _ = w.Write([]byte(`{"session_id":"s1","title":"planner","capabilities":["steer"]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			if registryUnavailable.Load() {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			_, _ = w.Write([]byte(`[{"session_id":"s1","title":"planner","capabilities":["steer"]}]`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			_, _ = w.Write([]byte(`{"event_id":"mention-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	handler, database := newTargetedMessageHandlerOn(t, listener.URL, clock)
	issue := createInteractionIssue(t, handler, "TEST", "Stranded retry during a listener outage", "before")
	comment := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Attempt 1 goes out fine.", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	settledCommentDeliveries(t, database, comment.ID)

	// A sender recorded attempt 2's resolution - pinning it to s1, the session its frame
	// reached - and died before it could send or settle. The claim is old enough to be
	// plainly abandoned.
	if _, err := database.Pool.Exec(context.Background(), `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at)
		values ($1, 'session:s1', 2, 'steer', 's1', 'pending', now() - interval '5 minutes')
	`, comment.ID); err != nil {
		t.Fatalf("strand attempt 2 pinned to s1: %v", err)
	}

	// The retry resumes attempt 2. Its recheck of the pin fails because the listener cannot
	// answer at all, not because s1 is gone.
	registryUnavailable.Store(true)
	retry := answerWhileHeld(t, clock, &calls, func() *httptest.ResponseRecorder {
		return dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/deliveries", map[string]any{
			"delivery": "steer",
		}, "alice")
	})
	if retry.Code != http.StatusCreated {
		t.Fatalf("retry during a listener outage: status=%d body=%s", retry.Code, retry.Body.String())
	}
	// The Retry's answer carries the attempt as the relay left it inside the request's wait for
	// the relay's outcome: the recheck of the pin is the relay's, made after the commit, and it
	// is tried again through the take-over window before the attempt settles, so the settled row
	// is what this reads (dispatch://INFRA-7343).
	relayOutOfItsRetriesOn(t, database, clock, &calls, comment.ID)
	settled := settledCommentDeliveriesOn(t, database, comment.ID, clock, &calls)
	if len(settled) != 2 || settled[1].Attempt != 2 || settled[1].State != "failed" ||
		settled[1].SessionID == nil || *settled[1].SessionID != "s1" {
		t.Fatalf("attempt settled during the outage = %#v, want the pin kept on a failed attempt", settled)
	}

	// The receipt that settle appended says what its row says, the session holding the frame
	// included: a recheck the listener could not answer must not un-name the recipient in the
	// event either.
	if receipts, row := commentDeliveryReceipts(t, database, comment.ID, "session:s1", 2),
		commentAttemptRow(t, database, comment.ID, "session:s1", 2); receipts != row {
		t.Fatalf("attempt 2 receipts = %q, want the one receipt %q its row owes", receipts, row)
	}

	// The listener recovers; the session the frame reached can still answer it, because the
	// outage failed the recheck rather than the recipient's own claim on the attempt.
	registryUnavailable.Store(false)
	reply := bearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 2,
		"target": "session:s1", "body": "It reached me before the outage.",
	})
	if reply.Code != http.StatusCreated {
		t.Fatalf("the recipient's reply after an outage-failed recheck: status=%d body=%s", reply.Code, reply.Body.String())
	}
}

// TestStrandedRoleAttemptRetriedDuringAnOutageKeepsThePinAndTheFirstReply is Deep1296b's case B: a
// role mention's attempt is already pinned to the session that held the role when it was
// resolved, and it is retried after the role has since moved to a different holder while that
// pinned session is briefly unreachable, so the retry's recheck of the pin fails without ever
// consulting the role. recordCommentIntentResolution must keep the original recipient - the same
// rule the message path already gets from recordPendingMessageDelivery's coalesce
// (commentRelay.prepare and messageRelay.prepare: a resumed attempt keeps
// its recipient, and only whether that recipient can still receive the mode is re-derived) -
// rather than treat a failed recheck as grounds to re-resolve the role and hand the attempt to
// whoever holds it now: the original recipient is who the listener's key names. The role's new
// holder, live, may answer an attempt sent for the role (lookUpRoleHolderReply), and since the
// original recipient answered first, its reply is the attempt's reply and the new holder's is
// answered with it.
//
// The recheck's "no live session" is a listener take-over's answer, which the retry tries again
// through the take-over window before it settles: the server runs on a fake clock the test moves
// through each backoff of that window while the retry runs (answerWhileCallsAreHeld), and the
// stand-in counts every call it serves, so no move cuts one short. Every other request is
// answered at once, with the fake standing still.
func TestStrandedRoleAttemptRetriedDuringAnOutageKeepsThePinAndTheFirstReply(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(time.Now())
	registry := &roleMentionRegistry{holder: "s1", s1Live: true}
	registry.calls.on(clock)
	listener := roleMentionListener(t, registry)
	handler, database := newTargetedMessageHandlerOn(t, listener.URL, clock)
	issue := createInteractionIssue(t, handler, "TEST", "Role mention outlives a listener outage", "before")
	patched := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"route": "role:reviewer"}, "alice")
	if patched.Code != http.StatusOK {
		t.Fatalf("set reviewer route: status=%d body=%s", patched.Code, patched.Body.String())
	}
	comment := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Keep this holder through an outage.", "mentions": []map[string]any{{"target": "role:reviewer"}},
	}))
	settledCommentDeliveries(t, database, comment.ID)

	// Attempt 1 sent to s1, the role's holder at creation. A sender strands it back to
	// pending, claimed long enough ago to be plainly abandoned; the row still names s1, the
	// session the frame reached.
	if _, err := database.Pool.Exec(context.Background(), `
		update comment_deliveries set state = 'pending', envelope_id = null, error = null, claimed_at = now() - interval '5 minutes'
		where comment_id = $1 and target = 'role:reviewer' and attempt = 1
	`, comment.ID); err != nil {
		t.Fatalf("strand attempt 1 pinned to s1: %v", err)
	}
	// An attempt a test moves back to pending moves its intent with it: an attempt whose intent
	// reads settled is a state no writer of this build leaves, and nothing would send it. The
	// intent goes an hour out and nothing is woken until the Retry has run, so no pass of the
	// relay takes it meanwhile (strandIntentsForARetry, dispatch://INFRA-7343).
	strandIntentsForARetry(t, database, comment.ID)

	// The role moves to s2 and s1 goes briefly unreachable, so the retry's recheck of the
	// pinned session fails without ever consulting the role.
	registry.update(func(state *roleMentionRegistry) {
		state.holder, state.s1Live, state.lookups, state.sent, state.sessionReads = "s2", false, 0, nil, 0
	})
	retry := answerWhileHeld(t, clock, &registry.calls, func() *httptest.ResponseRecorder {
		return dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/deliveries", map[string]any{
			"delivery": "steer",
		}, "alice")
	})
	if retry.Code != http.StatusCreated {
		t.Fatalf("retry during the outage: status=%d body=%s", retry.Code, retry.Body.String())
	}
	wakeTheRelay(t, database)
	// The Retry's answer carries the attempt as the relay left it inside the request's wait for
	// the relay's outcome; the relay rechecks the pin on every try before it settles the attempt,
	// so the settled row is what this reads. A role's attempt is tried again while it is within
	// the role holder wait of its own creation (intentShouldRetry, roleHolderWait), and a
	// transport failure's tries run to the day the intent was created, so the test runs both out.
	ageAttemptPastTheRoleHolderWait(t, database, "comment_deliveries", "comment_id", comment.ID)
	relayOutOfItsRetriesOn(t, database, clock, &registry.calls, comment.ID)
	settled := settledCommentDeliveriesOn(t, database, comment.ID, clock, &registry.calls)
	if len(settled) != 1 || settled[0].Attempt != 1 || settled[0].State != "failed" ||
		settled[0].SessionID == nil || *settled[0].SessionID != "s1" {
		t.Fatalf("attempt settled during the outage = %#v, want the pin on s1 kept", settled)
	}
	// "no live session" is what a listener take-over answers too, so the retry rechecks the pin
	// on every try of the take-over window before it settles; each read is of s1 itself.
	if seen := registry.seen(); seen.lookups != 0 || seen.sessionReads < 1 || len(seen.sent) != 0 {
		t.Fatalf("retry during the outage = lookups:%d session reads:%d sends:%#v, want the pin rechecked directly on each try and no send attempted",
			seen.lookups, seen.sessionReads, seen.sent)
	}

	// Attempt 1 already carried the receipt its creation send recorded; the outage settle pays
	// the second, and that one names s1 exactly as the row it was built from does.
	row := commentAttemptRow(t, database, comment.ID, "role:reviewer", 1)
	if receipts := commentDeliveryReceipts(t, database, comment.ID, "role:reviewer", 1); receipts != "sent///s1 | "+row {
		t.Fatalf("attempt 1 receipts = %q, want the creation receipt and the one %q the outage settle owes", receipts, row)
	}

	// s1 still holds the attempt, even though the role has since moved to s2, and its reply is
	// the attempt's. The role's new holder, s2, live, may answer an attempt sent for the role, and
	// is answered with that first reply, as a second reply to any attempt is.
	original := bearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1,
		"target": "role:reviewer", "body": "It reached me before the outage.",
	})
	if original.Code != http.StatusCreated {
		t.Fatalf("the original holder's reply after the outage: status=%d body=%s", original.Code, original.Body.String())
	}
	first := decodeBody[mentionedCommentRead](t, original)
	second := bearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s2"}, "attempt": 1,
		"target": "role:reviewer", "body": "I hold the role now.",
	})
	if second.Code != http.StatusOK || decodeBody[mentionedCommentRead](t, second).ID != first.ID {
		t.Fatalf("the new holder's reply after the first: status=%d body=%s, want 200 with the first reply %s", second.Code, second.Body.String(), first.ID)
	}
}

// A Retry in another mode of a mention attempt still pending, which no sender holds, follows a
// message's rule: the pending attempt settles failed, superseded by the mode change, and an
// attempt of the Retry's own opens and is sent in the asked mode; a Retry of a settled attempt
// opens its own attempt in the asked mode too. A Retry that completed the pending attempt in the
// mode it holds, as a comment's Retry did before release 1, fails. The modes the stand-in took are
// written on its own goroutine - the sends are the relay's, made after each write - so the test
// reads them under a lock (dispatch://INFRA-7343).
func TestAPendingMentionRetryInAnotherModeSupersedesTheAttempt(t *testing.T) {
	t.Parallel()
	var modes sync.Mutex
	sentModes := []string{}
	const sessions = `[{"session_id":"s1","title":"planner","capabilities":["btw","steer"]}]`
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			writeSessionRecord(t, w, sessions, "s1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var request struct {
				Payload string `json:"payload"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode mention mode send: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			var frame struct {
				Delivery struct {
					Mode string `json:"mode"`
				} `json:"delivery"`
			}
			if err := json.Unmarshal([]byte(request.Payload), &frame); err != nil {
				t.Errorf("decode mention mode frame: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			modes.Lock()
			sentModes = append(sentModes, frame.Delivery.Mode)
			modes.Unlock()
			_, _ = w.Write([]byte(`{"event_id":"mention-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	// taken is the modes the stand-in has been sent, read under the lock its handler writes them
	// under: the sends are the relay's, on a goroutine of its own.
	taken := func() []string {
		modes.Lock()
		defer modes.Unlock()
		return slices.Clone(sentModes)
	}
	handler, database := newTargetedMessageHandler(t, listener.URL)
	issue := createInteractionIssue(t, handler, "TEST", "Pending mention mode", "before")
	comment := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Retried in another mode.", "mentions": []map[string]any{{"target": "session:s1"}}, "delivery": "btw",
	}))
	settledCommentDeliveries(t, database, comment.ID)
	if _, err := database.Pool.Exec(context.Background(), `
		update comment_deliveries set state = 'pending', envelope_id = null, error = null, claimed_at = null
		where comment_id = $1 and target = 'session:s1' and attempt = 1
	`, comment.ID); err != nil {
		t.Fatalf("restore the pending BTW attempt: %v", err)
	}
	// An attempt a test moves back to pending moves its intent with it (Decision 1), which the
	// Retry settles beside the attempt; nothing wakes the relay for a row a test wrote.
	strandIntentsForARetry(t, database, comment.ID)
	modes.Lock()
	sentModes = nil
	modes.Unlock()
	supersede := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/deliveries", map[string]any{
		"delivery": "steer",
	}, "alice")
	if supersede.Code != http.StatusCreated {
		t.Fatalf("retry the pending BTW attempt in steer: status=%d body=%s", supersede.Code, supersede.Body.String())
	}
	wakeTheRelay(t, database)
	// Each Retry's own answer carries the attempt as the relay left it inside the request's wait,
	// so each outcome is read off the settled row.
	if attempts := settledCommentDeliveries(t, database, comment.ID); len(attempts) != 2 ||
		attempts[0].Attempt != 1 || attempts[0].Delivery != "btw" || attempts[0].State != "failed" ||
		deref(attempts[0].Error) != supersededByModeChangeText ||
		attempts[1].Attempt != 2 || attempts[1].Delivery != "steer" || attempts[1].State != "sent" {
		t.Fatalf("attempts after the Retry in steer = %#v, want the BTW attempt failed superseded and a second attempt sent in steer", attempts)
	}
	if sent := taken(); len(sent) != 1 || sent[0] != "steer" {
		t.Fatalf("modes sent after the Retry in steer = %#v, want [steer]", sent)
	}
	newRetry := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/deliveries", map[string]any{
		"delivery": "steer",
	}, "alice")
	if newRetry.Code != http.StatusCreated {
		t.Fatalf("retry the settled steer attempt: status=%d body=%s", newRetry.Code, newRetry.Body.String())
	}
	if attempts := settledCommentDeliveries(t, database, comment.ID); len(attempts) != 3 ||
		attempts[2].Attempt != 3 || attempts[2].Delivery != "steer" || attempts[2].State != "sent" {
		t.Fatalf("attempts after the Retry of the settled attempt = %#v, want a third attempt sent in steer", attempts)
	}
	if sent := taken(); len(sent) != 2 || sent[1] != "steer" {
		t.Fatalf("modes sent = %#v, want [steer steer]", sent)
	}
}

// TestPendingMentionRetryRechecksCapabilityAgainstCurrentRegistration proves a retry that
// completes a still-pending attempt refuses when the pinned session has since lost the
// requested delivery mode. The comment is created while s1 advertises steer and the send is
// deliberately held pending; before the retry runs, s1's live registration drops steer. A
// human retrying this delivery must see the identical refusal a fresh send would produce, not
// a stale "sent" recorded from a capability check that ran before the session's registration
// changed. This is the observable contract createCommentDelivery must honor for every retry.
func TestPendingMentionRetryRechecksCapabilityAgainstCurrentRegistration(t *testing.T) {
	t.Parallel()
	capabilities := []string{"steer"}
	sessionReads := 0
	sends := 0
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			sessionReads++
			_ = json.NewEncoder(w).Encode(map[string]any{
				"session_id": "s1", "title": "planner", "capabilities": capabilities,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"session_id": "s1", "title": "planner", "capabilities": capabilities},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			sends++
			_, _ = w.Write([]byte(`{"event_id":"mention-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	handler, database := newTargetedMessageHandler(t, listener.URL)
	issue := createInteractionIssue(t, handler, "TEST", "Pending mention capability drift", "before")
	comment := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Created while steer was advertised.", "mentions": []map[string]any{{"target": "session:s1"}}, "delivery": "steer",
	}))
	if settled := settledCommentDeliveries(t, database, comment.ID); len(settled) != 1 || settled[0].State != "sent" {
		t.Fatalf("initial delivery = %#v, want sent", settled)
	}
	if _, err := database.Pool.Exec(context.Background(), `
		update comment_deliveries set state = 'pending', envelope_id = null, error = null, claimed_at = null
		where comment_id = $1 and target = 'session:s1' and attempt = 1
	`, comment.ID); err != nil {
		t.Fatalf("restore pending delivery: %v", err)
	}
	strandIntentsForARetry(t, database, comment.ID)
	capabilities = []string{}
	sends = 0
	retry := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/deliveries", map[string]any{
		"delivery": "steer",
	}, "alice")
	if retry.Code != http.StatusCreated {
		t.Fatalf("retry pending delivery: status=%d body=%s", retry.Code, retry.Body.String())
	}
	wakeTheRelay(t, database)
	// The Retry resumes the attempt and the relay sends it, so the refusal is read off the
	// settled row rather than the answer, which carries the attempt pending where the relay had
	// not settled it within the request's second (dispatch://INFRA-7343, spec R5).
	settled := settledCommentDeliveries(t, database, comment.ID)
	if len(settled) != 1 {
		t.Fatalf("the retried comment's attempts = %#v, want its one", settled)
	}
	if attempt := settled[0]; attempt.Attempt != 1 || attempt.State != "failed" || attempt.Error == nil ||
		*attempt.Error != "session s1 (planner) does not advertise steer" || sends != 0 {
		t.Fatalf("pending retry reused stale capability: session reads=%d sends=%d attempt=%#v", sessionReads, sends, attempt)
	}
}

// TestInitialCommentDeliveryRechecksCapabilityAgainstCurrentRegistration proves the send of a
// fresh comment mention -- not just a later retry -- refuses when the target has lost the
// requested mode by the time it is sent. The write asks the listener nothing and commits the
// mention's delivery intent (dispatch://INFRA-7343), and the relay reads the registration when
// it sends, so what decides the send is the registration standing then, never one read inside
// the transaction that committed the attempt.
func TestInitialCommentDeliveryRechecksCapabilityAgainstCurrentRegistration(t *testing.T) {
	t.Parallel()
	capabilities := []string{"steer"}
	sessionReads := 0
	sends := 0
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			sessionReads++
			_ = json.NewEncoder(w).Encode(map[string]any{
				"session_id": "s1", "title": "planner", "capabilities": capabilities,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"session_id": "s1", "title": "planner", "capabilities": capabilities,
			}})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			sends++
			_, _ = w.Write([]byte(`{"event_id":"mention-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	// The server has no relay: the session drops the mode between the write and the send, which
	// is the moment this row is about, so the test relays the intent itself.
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
		envoyURL: listener.URL, clock: clocktest.Held(),
	})
	issue := createInteractionIssue(t, handler, "TEST", "Initial capability race", "before")
	comment := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body":     "Created while steer was advertised.",
		"mentions": []map[string]any{{"target": "session:s1"}},
		"delivery": "steer",
	}))
	capabilities = []string{}
	relaySeededIntents(t, served, database, comment.ID)
	settled := settledCommentDeliveries(t, database, comment.ID)
	if len(settled) != 1 {
		t.Fatalf("deliveries = %#v, want one", settled)
	}
	attempt := settled[0]
	if attempt.State != "failed" || attempt.Error == nil ||
		*attempt.Error != "session s1 (planner) does not advertise steer" || sends != 0 {
		t.Fatalf("the send reused a stale capability: session reads=%d sends=%d attempt=%#v", sessionReads, sends, attempt)
	}
}

// A Retry of a mention left pending resumes that attempt and commits its delivery intent; the
// relay is what sends it, and what the attempt settles with is the relay's own resolution of the
// target (dispatch://INFRA-7343, W4). An attempt that already carries a resolution keeps it, as
// every sender of a resumed attempt does (mentionResolutionFor): the routing decision of an
// attempt number stays fixed, so a role that found a holder between the first try and this one is
// not resolved again under that number, and the attempt settles with the error its first
// resolution recorded.
//
// The Retry's own answer carries that outcome only where the relay settled it within the
// request's second, so the settled row is what this row reads (spec R5).
func TestPendingUnresolvedMentionRetryKeepsTheOriginalError(t *testing.T) {
	t.Parallel()
	roleAvailable := false
	roleLookups := 0
	sends := 0
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/roles/reviewer":
			roleLookups++
			if !roleAvailable {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":"no holder for role reviewer"}`))
				return
			}
			_, _ = w.Write([]byte(`{"role":"reviewer","holder":"s2","title":"replacement","capabilities":["steer"]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			sends++
			_, _ = w.Write([]byte(`{"event_id":"unexpected-send","recipient":"s2"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	handler, database := newTargetedMessageHandlerOn(t, listener.URL, clocktest.Held())
	issue := createInteractionIssue(t, handler, "TEST", "Pending unresolved mention", "before")
	comment := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Keep the original resolution error.", "mentions": []map[string]any{{"target": "role:reviewer"}},
	}))
	if settled := settledCommentDeliveries(t, database, comment.ID); len(settled) != 1 || settled[0].Error == nil ||
		*settled[0].Error != "no holder for role reviewer" {
		t.Fatalf("initial unresolved delivery = %#v", settled)
	}
	if _, err := database.Pool.Exec(context.Background(), `
		update comment_deliveries set state = 'pending', envelope_id = null, error = null, claimed_at = null
		where comment_id = $1 and target = 'role:reviewer' and attempt = 1
	`, comment.ID); err != nil {
		t.Fatalf("restore pending unresolved delivery: %v", err)
	}
	// An attempt a test moves back to pending moves its intent with it: an attempt and its intent
	// are written together, and the Retry resumes the attempt under the intent it already holds
	// (Decision 1, insertDeliveryIntentTx).
	strandIntentsForARetry(t, database, comment.ID)
	roleAvailable = true
	sends = 0
	retry := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/deliveries", map[string]any{
		"delivery": "steer",
	}, "alice")
	if retry.Code != http.StatusCreated {
		t.Fatalf("complete pending unresolved attempt: status=%d body=%s", retry.Code, retry.Body.String())
	}
	wakeTheRelay(t, database)
	settled := settledCommentDeliveries(t, database, comment.ID)
	if len(settled) != 1 {
		t.Fatalf("the retried comment's attempts = %#v, want its one", settled)
	}
	if attempt := settled[0]; attempt.Attempt != 1 || attempt.SessionID != nil ||
		attempt.Delivery != "steer" || attempt.State != "failed" || attempt.Error == nil ||
		*attempt.Error != "no holder for role reviewer" {
		t.Fatalf("pending unresolved retry = %#v, want the original failed resolution", attempt)
	}
	if roleLookups != 1 || sends != 0 {
		t.Fatalf("pending unresolved retry = lookups:%d sends:%d, want no fresh decisions or sends", roleLookups, sends)
	}
}

// A listener that cannot answer whether a session lives is not a listener saying that session
// ended. The per-session read answers 503 here, as it does while the message bus is silent, and
// what the attempt records must be the listener's own reason: "no live session " is the prefix a
// mention's session pin is kept or dropped by (resolveMentionTarget in comment_delivery.go) and
// the text the dashboard prints, so wording an unanswered read that way would un-name a
// recipient that never went anywhere and tell a person to stop waiting on it.
//
// A 503 is a listener outage's answer, a transport failure the relay tries again for a day
// before it records the attempt failed (the outcome table of dispatch://INFRA-7343), so the test
// runs those retries out and reads the settled attempt: the server is on a fake clock that each
// wait moves through the window of every call the stand-in holds (relayOutOfItsRetriesOn,
// settledCommentDeliveriesOn), and the stand-in counts every call it serves, so no move cuts one
// short.
func TestMentionDuringAnUnanswerableRegistryReadIsNotRecordedAsNoLiveSession(t *testing.T) {
	t.Parallel()
	const busSilent = "envoy: the message bus did not answer: no responders available for request"
	var sends atomic.Int32
	clock := clocktest.New(time.Now())
	var calls listenerCalls
	calls.on(clock)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer calls.took()()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"` + busSilent + `"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(`[{"session_id":"s1","title":"planner","capabilities":["steer"]}]`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			sends.Add(1)
			_, _ = w.Write([]byte(`{"event_id":"mention-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	handler, database := newTargetedMessageHandlerOn(t, listener.URL, clock)
	issue := createInteractionIssue(t, handler, "TEST", "Mention while the bus is silent", "before")
	comment := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Does this reach you?", "mentions": []map[string]any{{"target": "session:s1"}},
		"delivery": "steer",
	}))
	relayOutOfItsRetriesOn(t, database, clock, &calls, comment.ID)
	settled := settledCommentDeliveriesOn(t, database, comment.ID, clock, &calls)
	if len(settled) != 1 || settled[0].Error == nil {
		t.Fatalf("deliveries = %#v, want one failed delivery", settled)
	}
	delivery := settled[0]
	if delivery.State != "failed" || sends.Load() != 0 {
		t.Fatalf("delivery during a silent bus = %#v sends=%d, want a failure and no send", delivery, sends.Load())
	}
	if failure := *delivery.Error; strings.HasPrefix(failure, contracts.NoLiveSession+" ") {
		t.Fatalf("delivery error = %q, want the listener's own reason, not an ended session", failure)
	} else if !strings.Contains(failure, busSilent) {
		t.Fatalf("delivery error = %q, want it to carry the listener's reason %q", failure, busSilent)
	}
}

// dispatch://INFRA-392. A role whose holder missed its heartbeats still has that holder: the
// listener keeps the claim and answers the lookup with holder_state unresponsive, so the
// delivery resolves to that session and its frame is stored for it until it answers again.
// Asked without the selector, the same listener answers 404 holder_lapsed - the answer that
// used to drop the message - so this also pins the selector every lookup must send.
//
// A record the registry itself calls gone is the other half: a 200 is not a live session, and
// the state, never the status code, says which.
func TestDeliveryResolvesAnUnresponsiveHolderAndRefusesAGoneOne(t *testing.T) {
	t.Parallel()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("include") != "unresponsive" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"role reviewer holder s1 lapsed","reason":"holder_lapsed","holder":"s1"}`))
			return
		}
		switch r.URL.Path {
		case "/v1/roles/reviewer":
			_, _ = w.Write([]byte(`{"role":"reviewer","holder":"s1","title":"reviewer","holder_state":"unresponsive",` +
				`"last_seen":1700000000000,"capabilities":["steer"]}`))
		case "/v1/registry/s2":
			_, _ = w.Write([]byte(`{"session_id":"s2","title":"retired","state":"gone","last_seen":1600000000000,` +
				`"capabilities":["steer"]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no live session"}`))
		}
	}))
	defer listener.Close()
	// A clock whose timers never fire, for the listener client and the server alike: the
	// listener's answers decide each route, and no listener call's window (envoy.CallWindow) ends
	// a lookup the listener answers late.
	held := clocktest.Held()
	served := &server{deps: Deps{Envoy: envoy.New(listener.URL, envoy.WithClock(held)), Clock: held}, lifetime: context.Background()}

	resolved := served.resolveDeliveryTarget(
		context.Background(), model.Route{Kind: "role", ID: "reviewer"}, "steer",
	)
	if resolved.resolveError != "" {
		t.Fatalf("a role whose holder is unresponsive: refused %q, want it delivered and stored for that holder", resolved.resolveError)
	}
	if resolved.sessionID != "s1" || resolved.title != "reviewer" {
		t.Fatalf("resolved %q (%q), want the unresponsive holder s1", resolved.sessionID, resolved.title)
	}

	gone := served.resolveDeliveryTarget(
		context.Background(), model.Route{Kind: "session", ID: "s2"}, "steer",
	)
	if gone.sessionID != "s2" || gone.resolveError != contracts.NoLiveSession+" s2" {
		t.Fatalf("a session the registry calls gone resolved %q with %q, want it refused as no live session", gone.sessionID, gone.resolveError)
	}
}
