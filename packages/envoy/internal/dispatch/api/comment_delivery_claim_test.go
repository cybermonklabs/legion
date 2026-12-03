package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The attempt a mention's write commits is a committed pending row before anything is sent: the
// relay reads it when it sends, and a Retry of an attempt still pending completes that attempt
// rather than opening another. The state the stand-in reads mid-send is written on its own
// goroutine, so it is kept under a lock the test reads it through: the send is the relay's, not
// the request's (dispatch://INFRA-7343).
func TestMentionDeliveryPersistsPendingBeforeSendAndRetryCompletesIt(t *testing.T) {
	t.Parallel()
	var database *store.Store
	var duringSend sync.Mutex
	pendingDuringSend := "not observed"
	const sessions = `[{"session_id":"s1","title":"planner","capabilities":["steer"]}]`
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
				t.Fatalf("decode Envoy send request: %v", err)
			}
			var frame struct {
				Event struct {
					Payload struct {
						ID string `json:"id"`
					} `json:"payload"`
				} `json:"event"`
			}
			if err := json.Unmarshal([]byte(request.Payload), &frame); err != nil {
				t.Fatalf("decode mention delivery frame: %v", err)
			}
			var state string
			err := database.Pool.QueryRow(context.Background(), `
				select state from comment_deliveries where comment_id = $1 and target = 'session:s1' and attempt = 1
			`, frame.Event.Payload.ID).Scan(&state)
			duringSend.Lock()
			if err != nil {
				pendingDuringSend = err.Error()
			} else {
				pendingDuringSend = state
			}
			duringSend.Unlock()
			_, _ = w.Write([]byte(`{"event_id":"mention-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	var handler http.Handler
	handler, database = newTargetedMessageHandler(t, listener.URL)
	issue := createInteractionIssue(t, handler, "TEST", "Durable pending mention", "before")
	comment := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "This delivery must be durable before its send.", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	settledCommentDeliveries(t, database, comment.ID)
	duringSend.Lock()
	observed := pendingDuringSend
	duringSend.Unlock()
	if observed != "pending" {
		t.Fatalf("delivery state during send = %q, want pending row committed before sending", observed)
	}
	if _, err := database.Pool.Exec(context.Background(), `
		update comment_deliveries set state = 'pending', envelope_id = null, error = null, claimed_at = null
		where comment_id = $1 and target = 'session:s1' and attempt = 1
	`, comment.ID); err != nil {
		t.Fatalf("restore pending delivery: %v", err)
	}
	// An attempt a test moves back to pending moves its intent with it, and the Retry resumes it
	// under that intent (Decision 1); nothing wakes the relay for a row a test wrote.
	strandIntentsForARetry(t, database, comment.ID)
	retry := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/deliveries", map[string]any{
		"delivery": "steer",
	}, "alice")
	if retry.Code != http.StatusCreated {
		t.Fatalf("retry pending mention: status=%d body=%s", retry.Code, retry.Body.String())
	}
	wakeTheRelay(t, database)
	// The Retry's own answer carries the attempt as the relay left it inside the request's wait,
	// so the outcome is read off the settled row.
	if attempts := settledCommentDeliveries(t, database, comment.ID); len(attempts) != 1 ||
		attempts[0].Attempt != 1 || attempts[0].State != "sent" {
		t.Fatalf("retried pending attempt = %#v, want attempt 1 completed as sent", attempts)
	}
	var attempts int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from comment_deliveries where comment_id = $1 and target = 'session:s1'
	`, comment.ID).Scan(&attempts); err != nil {
		t.Fatalf("count mention attempts: %v", err)
	}
	if attempts != 1 {
		t.Fatalf("mention attempts after pending retry = %d, want 1", attempts)
	}
}

func TestConcurrentMentionRetryResolvesNewAttemptUnderLock(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	roleHolder := "s1"
	roleLookups := 0
	blockS1 := false
	started := make(chan struct{})
	release := make(chan struct{})
	sent := []string{}
	const sessions = `[{"session_id":"s1","title":"planner","capabilities":["steer"]}]`
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/roles/reviewer":
			mu.Lock()
			roleLookups++
			holder := roleHolder
			mu.Unlock()
			_, _ = w.Write([]byte(`{"role":"reviewer","holder":"` + holder + `","title":"reviewer","capabilities":["steer"]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			writeSessionRecord(t, w, sessions, "s1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var request struct {
				TargetSession string `json:"target_session"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Fatalf("decode retry send: %v", err)
			}
			mu.Lock()
			block := blockS1 && request.TargetSession == "s1"
			if block {
				blockS1 = false
				close(started)
			}
			mu.Unlock()
			if block {
				<-release
			}
			mu.Lock()
			sent = append(sent, request.TargetSession)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"event_id":"mention-envelope","recipient":"` + request.TargetSession + `"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	handler, database, deps := newTestServer(t, testServerOptions{envoyURL: listener.URL, clock: clocktest.Held()})
	direct := directServer(deps)
	issue := createInteractionIssue(t, handler, "TEST", "Concurrent mention retry", "before")
	created := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Retry with the new holder after the original completes.", "mentions": []map[string]any{{"target": "role:reviewer"}},
	}))
	settledCommentDeliveries(t, database, created.ID)
	if _, err := database.Pool.Exec(context.Background(), `
		update comment_deliveries set state = 'pending', envelope_id = null, error = null, claimed_at = null
		where comment_id = $1 and target = 'role:reviewer' and attempt = 1
	`, created.ID); err != nil {
		t.Fatalf("restore concurrent pending delivery: %v", err)
	}
	comment, err := direct.loadComment(context.Background(), database.Pool, created.ID)
	if err != nil {
		t.Fatalf("load retry comment: %v", err)
	}
	event, err := direct.loadCommentCreatedEvent(context.Background(), database.Pool, comment)
	if err != nil {
		t.Fatalf("load retry event: %v", err)
	}
	stale := ResolvedMention{Target: "role:reviewer", Delivery: "steer", SessionID: new("s1"), attemptSessionID: "s1"}
	mu.Lock()
	blockS1 = true
	sent = nil
	mu.Unlock()
	type deliveryResult struct {
		attempt model.CommentDelivery
		held    *mentionHeldForOrder
		err     error
	}
	first := make(chan deliveryResult, 1)
	second := make(chan deliveryResult, 1)
	go func() {
		attempt, held, err := direct.deliverResolvedCommentMention(
			context.Background(), comment, event, stale, model.Actor{Kind: "user", ID: "alice"}, attemptClaim{}, direct.newTakeoverRetry(),
		)
		first <- deliveryResult{attempt: attempt, held: held, err: err}
	}()
	<-started
	mu.Lock()
	roleHolder = "s2"
	mu.Unlock()
	go func() {
		attempt, held, err := direct.deliverResolvedCommentMention(
			context.Background(), comment, event, stale, model.Actor{Kind: "user", ID: "bob"}, attemptClaim{}, direct.newTakeoverRetry(),
		)
		second <- deliveryResult{attempt: attempt, held: held, err: err}
	}()
	close(release)
	firstResult := <-first
	secondResult := <-second
	if firstResult.err != nil || secondResult.err != nil || firstResult.held != nil || secondResult.held != nil {
		t.Fatalf("concurrent retries: first=%#v second=%#v", firstResult, secondResult)
	}
	if firstResult.attempt.Attempt != 1 || firstResult.attempt.SessionID == nil || *firstResult.attempt.SessionID != "s1" {
		t.Fatalf("first retry = %#v, want original pending attempt for s1", firstResult.attempt)
	}
	if secondResult.attempt.Attempt != 2 || secondResult.attempt.SessionID == nil || *secondResult.attempt.SessionID != "s2" {
		t.Fatalf("second retry = %#v, want new attempt resolved to s2", secondResult.attempt)
	}
	mu.Lock()
	defer mu.Unlock()
	// Each retry sends exactly once, to the session its own attempt resolved. The two sends
	// no longer run one after the other: the claim transaction commits before the listener is
	// called, so which of them reaches the listener first is a race by design.
	sort.Strings(sent)
	if roleLookups != 2 || len(sent) != 2 || sent[0] != "s1" || sent[1] != "s2" {
		t.Fatalf("concurrent retry decisions = lookups:%d sends:%#v, want one send to the original s1 and one to the fresh s2", roleLookups, sent)
	}
}

// A sender that dies between committing its attempt and recording the outcome leaves the
// attempt pending and claimed. While that claim could still belong to a live sender a retry
// takes an attempt of its own, which goes under the original attempt's key, so the listener
// deduplicates a send that did land. Once the first attempt is plainly abandoned a retry resumes
// it, under its original number; the relay then settles it superseded with nothing sent, the
// attempt beside it having delivered the comment under that very key already
// (model.MentionAttemptDeliveredLaterSQL, dispatch://INFRA-7343).
func TestAbandonedMentionAttemptIsResumedUnderItsOriginalIdempotencyKey(t *testing.T) {
	t.Parallel()
	keys := []string{}
	const sessions = `[{"session_id":"s1","title":"planner","capabilities":["steer"]}]`
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			writeSessionRecord(t, w, sessions, "s1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var request struct {
				IdempotencyKey string `json:"idempotency_key"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode resumed send: %v", err)
			}
			keys = append(keys, request.IdempotencyKey)
			_, _ = w.Write([]byte(`{"event_id":"mention-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	handler, database := newTargetedMessageHandler(t, listener.URL)
	issue := createInteractionIssue(t, handler, "TEST", "Abandoned mention attempt", "before")
	comment := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "The sender dies before it hears back.", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	original := comment.ID + ":session:s1:steer"
	settledCommentDeliveries(t, database, comment.ID)
	if len(keys) != 1 || keys[0] != original {
		t.Fatalf("original send keys = %#v, want %q", keys, original)
	}

	// A sender committed attempt 1 and has not come back yet.
	if _, err := database.Pool.Exec(context.Background(), `
		update comment_deliveries set state = 'pending', envelope_id = null, error = null, claimed_at = now()
		where comment_id = $1 and target = 'session:s1' and attempt = 1
	`, comment.ID); err != nil {
		t.Fatalf("hold attempt 1: %v", err)
	}
	keys = nil
	held := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/deliveries", map[string]any{
		"delivery": "steer",
	}, "alice")
	if held.Code != http.StatusCreated {
		t.Fatalf("retry beside a held attempt: status=%d body=%s", held.Code, held.Body.String())
	}
	// The Retry commits the attempt's delivery intent and sends nothing itself, so what the send
	// came to is read off the settled row: its answer carries the attempt pending where the relay
	// had not settled it within the request's second (spec R5, dispatch://INFRA-7343).
	beside := waitForCommentDeliveries(t, database, comment.ID, "the retry's own attempt settled",
		func(attempts []model.CommentDelivery) bool {
			return len(attempts) == 2 && attempts[1].State != "pending"
		})
	if beside[1].Attempt != 2 || beside[1].State != "sent" {
		t.Fatalf("retry beside a held attempt = %#v, want its own attempt 2", beside[1])
	}
	// The key carries no attempt number: it is the mention's target and the mode the comment
	// recorded on the mention, so a retry beside a live claim opens its own attempt ROW (nobody
	// drives the held one) but sends under the SAME key as the original - if the held attempt's
	// send lands too, the stream recognises the repeat and this one settles as a duplicate
	// rather than a second delivery.
	if len(keys) != 1 || keys[0] != original {
		t.Fatalf("held-attempt retry keys = %#v, want the same key %q", keys, original)
	}

	// The holder never came back: the claim is old enough to be plainly abandoned.
	if _, err := database.Pool.Exec(context.Background(), `
		update comment_deliveries set claimed_at = now() - interval '5 minutes'
		where comment_id = $1 and target = 'session:s1' and attempt = 1
	`, comment.ID); err != nil {
		t.Fatalf("abandon attempt 1: %v", err)
	}
	keys = nil
	// An attempt a test moves back to pending moves its intent with it, and the Retry resumes it
	// under that intent (Decision 1); nothing wakes the relay for a row a test wrote.
	strandIntentsForARetry(t, database, comment.ID)
	resumed := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/deliveries", map[string]any{
		"delivery": "steer",
	}, "alice")
	if resumed.Code != http.StatusCreated {
		t.Fatalf("resume the abandoned attempt: status=%d body=%s", resumed.Code, resumed.Body.String())
	}
	wakeTheRelay(t, database)
	settled := waitForCommentDeliveries(t, database, comment.ID, "the resumed attempt settled",
		func(attempts []model.CommentDelivery) bool {
			return len(attempts) == 2 && attempts[0].State != "pending"
		})
	// The resumed attempt is the one the Retry took over, and the relay settles it superseded
	// with nothing sent: the attempt beside it delivered the comment under the very key this one
	// would have gone under, so the recipient keeps its one copy.
	if attempt := settled[0]; attempt.Attempt != 1 || attempt.State != "failed" ||
		attempt.Error == nil || *attempt.Error != mentionSupersededError {
		t.Fatalf("resumed attempt = %#v, want it settled superseded by the attempt that delivered the comment", attempt)
	}
	if len(keys) != 0 {
		t.Fatalf("resumed send keys = %#v, want none: the comment was delivered under %q already", keys, original)
	}
	var attempts int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from comment_deliveries where comment_id = $1 and target = 'session:s1'
	`, comment.ID).Scan(&attempts); err != nil {
		t.Fatalf("count attempts: %v", err)
	}
	if attempts != 2 {
		t.Fatalf("attempts = %d, want the original and the one taken beside its held claim", attempts)
	}
}

// A claim transaction commits its attempt as pending before anything is resolved, so a sender
// that never returns strands a row with no pinned session and no resolve error. That attempt was
// never sent: once its claim lapses the next retry must resolve it and send it, under its own
// number and idempotency key, not report it undeliverable without ever calling the listener.
func TestStrandedMentionAttemptIsResolvedRatherThanFailedUnsent(t *testing.T) {
	t.Parallel()
	keys := []string{}
	const sessions = `[{"session_id":"s1","title":"planner","capabilities":["steer"]}]`
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			writeSessionRecord(t, w, sessions, "s1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var request struct {
				IdempotencyKey string `json:"idempotency_key"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode stranded send: %v", err)
			}
			keys = append(keys, request.IdempotencyKey)
			_, _ = w.Write([]byte(`{"event_id":"mention-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	handler, database := newTargetedMessageHandler(t, listener.URL)
	issue := createInteractionIssue(t, handler, "TEST", "Stranded mention attempt", "before")
	comment := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body":     "The client gives up while the listener is still answering.",
		"mentions": []map[string]any{{"target": "session:s1"}},
	}))
	settledCommentDeliveries(t, database, comment.ID)

	// Exactly what openCommentDeliveryAttempt leaves behind when its sender never comes back:
	// pending, claimed, and carrying neither a session nor a resolve error. The claim is old
	// enough to be plainly abandoned.
	if _, err := database.Pool.Exec(context.Background(), `
		update comment_deliveries
		set state = 'pending', session_id = null, envelope_id = null, error = null, resolve_error = null,
		    claimed_at = now() - interval '5 minutes'
		where comment_id = $1 and target = 'session:s1' and attempt = 1
	`, comment.ID); err != nil {
		t.Fatalf("strand attempt 1: %v", err)
	}
	keys = nil
	// An attempt a test moves back to pending moves its intent with it, and the Retry resumes it
	// under that intent (Decision 1); nothing wakes the relay for a row a test wrote.
	strandIntentsForARetry(t, database, comment.ID)

	resumed := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/deliveries", map[string]any{
		"delivery": "steer",
	}, "alice")
	if resumed.Code != http.StatusCreated {
		t.Fatalf("resume the stranded attempt: status=%d body=%s", resumed.Code, resumed.Body.String())
	}
	wakeTheRelay(t, database)
	// The relay resolves the stranded attempt and sends it; the Retry's answer carries it pending
	// where the relay had not settled it within the request's second (spec R5).
	settled := settledCommentDeliveries(t, database, comment.ID)
	if attempt := settled[0]; attempt.Attempt != 1 || attempt.State != "sent" || attempt.Error != nil ||
		attempt.SessionID == nil || *attempt.SessionID != "s1" {
		t.Fatalf("resumed stranded attempt = %#v, want attempt 1 sent to the live session s1", attempt)
	}
	original := comment.ID + ":session:s1:steer"
	if len(keys) != 1 || keys[0] != original {
		t.Fatalf("stranded-attempt send keys = %#v, want one send under the original key %q", keys, original)
	}
	var attempts int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from comment_deliveries where comment_id = $1 and target = 'session:s1'
	`, comment.ID).Scan(&attempts); err != nil {
		t.Fatalf("count attempts: %v", err)
	}
	if attempts != 1 {
		t.Fatalf("attempts = %d, want the stranded attempt resumed rather than a second one opened", attempts)
	}
}
