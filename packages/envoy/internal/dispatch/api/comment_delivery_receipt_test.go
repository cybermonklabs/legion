package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Each session a comment mentions replies to its own delivery the moment the comment has
// answered, because the comment's creation pinned each attempt to the session its target resolved
// to: only a lookup that answers inside mentionLookupTimeout on the server's clock pins one
// (resolveMentionTarget), and an attempt left unpinned names nobody's delivery until the mention's
// sender resolves it after the commit, so a reply before that is refused. Each case runs on a held
// clock, on which that bound never runs out and every lookup counts as answered when the stand-in
// answers it, and checks that the comment answered with each attempt pinned before any session
// replies (requirePinnedAtCreation).
func TestMentionRepliesAddressEachDeliveredTarget(t *testing.T) {
	t.Parallel()
	t.Run("different sessions", func(t *testing.T) {
		const sessions = `[{"session_id":"s1","title":"planner","capabilities":["steer"]},` +
			`{"session_id":"s2","title":"reviewer","capabilities":["steer"]}]`
		listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
				writeSessionRecord(t, w, sessions, "s1")
			case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s2":
				writeSessionRecord(t, w, sessions, "s2")
			case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
				_, _ = w.Write([]byte(sessions))
			case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
				_, _ = w.Write([]byte(`{"event_id":"mention-envelope","recipient":"s1"}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer listener.Close()
		handler, database := newTargetedMessageHandlerOn(t, listener.URL, clocktest.Held())
		issue := createInteractionIssue(t, handler, "TEST", "Mention reply targets", "before")
		comment := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
			"body":     "Both reviewers need to answer.",
			"mentions": []map[string]any{{"target": "session:s1"}, {"target": "session:s2"}},
		}))
		requirePinnedAtCreation(t, database, comment, map[string]string{"session:s1": "s1", "session:s2": "s2"})
		for _, target := range []string{"session:s1", "session:s2"} {
			sessionID := target[len("session:"):]
			response := bearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/reply", map[string]any{
				"actor": map[string]any{"kind": "session", "id": sessionID}, "target": target, "attempt": 1,
				"body": "Reply from " + sessionID,
			})
			if response.Code != http.StatusCreated {
				t.Fatalf("%s reply: status=%d body=%s", target, response.Code, response.Body.String())
			}
		}
	})

	t.Run("role and direct mention share a session", func(t *testing.T) {
		const sessions = `[{"session_id":"s1","title":"planner","capabilities":["steer"]}]`
		listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
				writeSessionRecord(t, w, sessions, "s1")
			case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
				_, _ = w.Write([]byte(sessions))
			case r.Method == http.MethodGet && r.URL.Path == "/v1/roles/reviewer":
				_, _ = w.Write([]byte(`{"role":"reviewer","holder":"s1","title":"planner","capabilities":["steer"]}`))
			case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
				_, _ = w.Write([]byte(`{"event_id":"mention-envelope","recipient":"s1"}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer listener.Close()
		handler, database := newTargetedMessageHandlerOn(t, listener.URL, clocktest.Held())
		issue := createInteractionIssue(t, handler, "TEST", "Same-session mention reply targets", "before")
		comment := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
			"body":     "One session received two mention targets.",
			"mentions": []map[string]any{{"target": "role:reviewer"}, {"target": "session:s1"}},
		}))
		requirePinnedAtCreation(t, database, comment, map[string]string{"role:reviewer": "s1", "session:s1": "s1"})
		for _, target := range []string{"role:reviewer", "session:s1"} {
			response := bearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/reply", map[string]any{
				"actor": map[string]any{"kind": "session", "id": "s1"}, "target": target, "attempt": 1,
				"body": "Reply for " + target,
			})
			if response.Code != http.StatusCreated {
				t.Fatalf("%s reply: status=%d body=%s", target, response.Code, response.Body.String())
			}
		}
	})
}

// requirePinnedAtCreation fails unless the comment answered with one attempt for each of its
// mentions, each naming the session its send reached (sessions, by target). The create answers
// those attempts pending and names no session: this build's write commits each mention's
// delivery intent and resolves nothing, and the relay names the session when it sends it
// (dispatch://INFRA-7343), so the pins are read off the settled rows.
func requirePinnedAtCreation(t *testing.T, database *store.Store, comment mentionedCommentRead, sessions map[string]string) {
	t.Helper()
	if len(comment.Deliveries) != len(sessions) {
		t.Fatalf("the comment answered %d attempts, want one per mention (%v)", len(comment.Deliveries), sessions)
	}
	settled := settledCommentDeliveries(t, database, comment.ID)
	pinned := make(map[string]string, len(settled))
	for _, delivery := range settled {
		pinned[delivery.Target] = deref(delivery.SessionID)
	}
	if len(settled) != len(sessions) || !maps.Equal(pinned, sessions) {
		t.Fatalf("the comment's attempts settled pinned to %v (%d attempts), want one per mention pinned to %v",
			pinned, len(settled), sessions)
	}
}

func TestInitialMentionDeliveryDoesNotAppendAfterReplyConsumesPending(t *testing.T) {
	t.Parallel()
	sent := []map[string]any{}
	const sessions = `[{"session_id":"s1","title":"planner","capabilities":["steer"]}]`
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			writeSessionRecord(t, w, sessions, "s1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var request map[string]any
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode initial mention send: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			sent = append(sent, request)
			_, _ = w.Write([]byte(`{"event_id":"mention-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	handler, database, deps := newTestServer(t, testServerOptions{envoyURL: listener.URL})
	direct := directServer(deps)
	issue := createInteractionIssue(t, handler, "TEST", "Answered pending mention", "before")
	created := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Reply before sender updates.", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	settledCommentDeliveries(t, database, created.ID)
	if _, err := database.Pool.Exec(context.Background(), `
		update comment_deliveries set state = 'pending', envelope_id = null, error = null, claimed_at = null
		where comment_id = $1 and target = 'session:s1' and attempt = 1
	`, created.ID); err != nil {
		t.Fatalf("restore pending attempt: %v", err)
	}
	reply := bearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+created.ID+"/reply", map[string]any{
		"actor":   map[string]any{"kind": "session", "id": "s1"},
		"target":  "session:s1",
		"attempt": 1,
		"body":    "The frame arrived.",
	})
	if reply.Code != http.StatusCreated {
		t.Fatalf("consume pending attempt: status=%d body=%s", reply.Code, reply.Body.String())
	}
	comment, err := direct.loadComment(context.Background(), database.Pool, created.ID)
	if err != nil {
		t.Fatalf("load comment for initial delivery: %v", err)
	}
	event, err := direct.loadCommentCreatedEvent(context.Background(), database.Pool, comment)
	if err != nil {
		t.Fatalf("load comment-created event: %v", err)
	}
	sent = nil
	attempt, held, err := direct.deliverResolvedCommentMention(
		context.Background(),
		comment,
		event,
		ResolvedMention{Target: "session:s1", Delivery: "steer", SessionID: new("s1"), attemptSessionID: "s1"},
		model.Actor{Kind: "user", ID: "alice"},
		attemptClaim{attempt: 1},
		direct.newTakeoverRetry(),
	)
	if err != nil || held != nil {
		t.Fatalf("complete initial mention after its answer: %v (waits %+v)", err, held)
	}
	if attempt.Attempt != 1 || attempt.ReplyID == nil || len(sent) != 0 {
		t.Fatalf("initial mention after answer = attempt:%#v sends:%#v, want its existing answered attempt and no second send", attempt, sent)
	}
	var attempts int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from comment_deliveries where comment_id = $1 and target = 'session:s1'
	`, created.ID).Scan(&attempts); err != nil {
		t.Fatalf("count attempts after initial race: %v", err)
	}
	if attempts != 1 {
		t.Fatalf("attempts after initial race = %d, want 1", attempts)
	}
}

func TestInitialMentionDeliveryReturnsFailedAttemptAfterErrorReplyConsumesPending(t *testing.T) {
	t.Parallel()
	const sessions = `[{"session_id":"s1","title":"planner","capabilities":["steer"]}]`
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			writeSessionRecord(t, w, sessions, "s1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			_, _ = w.Write([]byte(`{"event_id":"mention-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	handler, database, deps := newTestServer(t, testServerOptions{envoyURL: listener.URL})
	direct := directServer(deps)
	issue := createInteractionIssue(t, handler, "TEST", "Failed answered pending mention", "before")
	created := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Error reply before sender updates.", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	settledCommentDeliveries(t, database, created.ID)
	if _, err := database.Pool.Exec(context.Background(), `
		update comment_deliveries set state = 'pending', envelope_id = null, error = null, claimed_at = null
		where comment_id = $1 and target = 'session:s1' and attempt = 1
	`, created.ID); err != nil {
		t.Fatalf("restore pending attempt: %v", err)
	}
	reply := bearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+created.ID+"/reply", map[string]any{
		"actor":   map[string]any{"kind": "session", "id": "s1"},
		"target":  "session:s1",
		"attempt": 1,
		"error":   "The agent could not answer.",
	})
	if reply.Code != http.StatusOK {
		t.Fatalf("consume pending attempt with error: status=%d body=%s", reply.Code, reply.Body.String())
	}
	comment, err := direct.loadComment(context.Background(), database.Pool, created.ID)
	if err != nil {
		t.Fatalf("load comment for initial delivery: %v", err)
	}
	event, err := direct.loadCommentCreatedEvent(context.Background(), database.Pool, comment)
	if err != nil {
		t.Fatalf("load comment-created event: %v", err)
	}
	attempt, held, err := direct.deliverResolvedCommentMention(
		context.Background(),
		comment,
		event,
		ResolvedMention{Target: "session:s1", Delivery: "steer", SessionID: new("s1"), attemptSessionID: "s1"},
		model.Actor{Kind: "user", ID: "alice"},
		attemptClaim{attempt: 1},
		direct.newTakeoverRetry(),
	)
	if err != nil || held != nil {
		t.Fatalf("complete initial mention after an error reply: %v (waits %+v)", err, held)
	}
	if attempt.Attempt != 1 || attempt.State != "failed" || attempt.Error == nil ||
		*attempt.Error != "The agent could not answer." || attempt.ReplyID != nil {
		t.Fatalf("initial mention after error reply = %#v, want its terminal failed attempt", attempt)
	}
	var attempts int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from comment_deliveries where comment_id = $1 and target = 'session:s1'
	`, created.ID).Scan(&attempts); err != nil {
		t.Fatalf("count attempts after error race: %v", err)
	}
	if attempts != 1 {
		t.Fatalf("attempts after error race = %d, want 1", attempts)
	}
}

// Two senders hold one attempt when the first outlives the claim lease and a retry resumes
// what it left pending. If a reply then settles that attempt with a body mid-send, the receipt
// the answered row owes belongs to the sender the claim names: the one whose claim lapsed pays
// nothing, or the attempt carries two receipts saying the same thing. The server's clock is held,
// so the listener client's window on the resumed send never ends while the session's reply is
// written from inside it: that send answers only once the reply is done, however long it takes.
// Nothing here meets a take-over's failure, so no timer of the server's has to fire.
//
// The resumed send is the relay's, made after the Retry has answered (dispatch://INFRA-7343), so
// the stand-in's switch is an atomic the relay's goroutine reads, and the receipts are read once
// the relay has settled the intent the Retry resumed (awaitIntentsSettled).
func TestASenderPastItsLeaseLeavesTheResumedAttemptsReceiptAlone(t *testing.T) {
	t.Parallel()
	var handler http.Handler
	var answerTheSend atomic.Bool
	const sessions = `[{"session_id":"s1","title":"planner","capabilities":["steer"]}]`
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			writeSessionRecord(t, w, sessions, "s1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			if answerTheSend.Load() {
				var request struct {
					Payload string `json:"payload"`
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Errorf("decode mention send: %v", err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				var frame struct {
					Delivery struct {
						Attempt   int    `json:"attempt"`
						CommentID string `json:"comment_id"`
						Target    string `json:"target"`
					} `json:"delivery"`
				}
				if err := json.Unmarshal([]byte(request.Payload), &frame); err != nil {
					t.Errorf("decode mention delivery frame: %v", err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				reply := bearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+frame.Delivery.CommentID+"/reply", map[string]any{
					"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": frame.Delivery.Attempt,
					"target": frame.Delivery.Target, "body": "Answered before the resumed send returned.",
				})
				if reply.Code != http.StatusCreated {
					t.Errorf("reply from inside the resumed send: status=%d body=%s", reply.Code, reply.Body.String())
				}
			}
			_, _ = w.Write([]byte(`{"event_id":"mention-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	handler, database, deps := newTestServer(t, testServerOptions{envoyURL: listener.URL, clock: clocktest.Held()})
	issue := createInteractionIssue(t, handler, "TEST", "Mention answered under a resumed claim", "before")
	comment := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Answer this while a lapsed sender is still out there.", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	settledCommentDeliveries(t, database, comment.ID)

	// Attempt 1 as a sender that claimed it two minutes ago and has not come back left it:
	// pending, and past the claim lease. lapsed is that sender's own claim, the token its
	// settle transaction carries.
	ctx := context.Background()
	var lapsed time.Time
	if err := database.Pool.QueryRow(ctx, `
		update comment_deliveries
		set state = 'pending', envelope_id = null, error = null, claimed_at = now() - interval '2 minutes'
		where comment_id = $1 and target = 'session:s1' and attempt = 1
		returning claimed_at
	`, comment.ID).Scan(&lapsed); err != nil {
		t.Fatalf("leave attempt 1 claimed by a stalled sender: %v", err)
	}

	// The retry resumes attempt 1 under a claim of its own, and the session answers its frame
	// mid-send, so that sender's settle transaction pays the receipt the answered row owes. An
	// attempt a test moves back to pending moves its intent with it, and the Retry resumes it
	// under that intent (Decision 1); nothing wakes the relay for a row a test wrote.
	strandIntentsForARetry(t, database, comment.ID)
	answerTheSend.Store(true)
	resumed := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/deliveries", map[string]any{
		"delivery": "steer",
	}, "alice")
	if resumed.Code != http.StatusCreated {
		t.Fatalf("resume the lapsed attempt: status=%d body=%s", resumed.Code, resumed.Body.String())
	}
	if attempt := decodeBody[commentDeliveryRead](t, resumed); attempt.Attempt != 1 {
		t.Fatalf("the retry took attempt %d, want the lapsed attempt 1 resumed", attempt.Attempt)
	}
	wakeTheRelay(t, database)
	awaitIntentsSettled(t, database, comment.ID)
	answerTheSend.Store(false)
	// Attempt 1 already carried the receipt its creation send recorded, which the reset above
	// left behind; the resumed send pays the one the reply left owing, and it is that one that
	// has to agree with the row.
	row := commentAttemptRow(t, database, comment.ID, "session:s1", 1)
	before := commentDeliveryReceipts(t, database, comment.ID, "session:s1", 1)
	if before != "sent///s1 | "+row {
		t.Fatalf("receipts after the resumed send = %q, want the creation receipt and the one %q the answered row owes", before, row)
	}

	// The stalled sender finally returns and settles the attempt it still thinks it holds.
	stalled := directServer(deps)
	stored, err := stalled.loadComment(ctx, database.Pool, comment.ID)
	if err != nil {
		t.Fatalf("load the comment: %v", err)
	}
	session := "s1"
	envelope := "stalled-envelope"
	settled, err := stalled.completeCommentDelivery(
		ctx, stored, model.CommentDelivery{
			CommentID: stored.ID, Target: "session:s1", Attempt: 1, Delivery: "steer", SessionID: &session,
		},
		model.Actor{Kind: "user", ID: "alice"}, attemptClaim{attempt: 1, claimedAt: lapsed},
		sendOutcome{envelopeID: &envelope},
	)
	if err != nil {
		t.Fatalf("the stalled sender's settle: %v", err)
	}
	if settled.State != "sent" || settled.ReplyID == nil {
		t.Fatalf("the stalled sender read back %#v, want the row the reply settled", settled)
	}

	if after := commentDeliveryReceipts(t, database, comment.ID, "session:s1", 1); after != before {
		t.Fatalf("receipts after the stalled sender returned = %q, want %q, unchanged", after, before)
	}
	if now := commentAttemptRow(t, database, comment.ID, "session:s1", 1); now != row {
		t.Fatalf("attempt row = %q, want %q: the stalled sender must not overwrite it", now, row)
	}
}

// A retry's attempt row is opened before anything is resolved, so what names the session that
// attempt is being sent to is the send itself rather than the comment that created the mention.
// The mentioned session answers the frame from inside that send, exactly as it does on the
// attempt the comment's creation opened; an attempt row that named nobody would refuse its own
// recipient's reply, and the attempt would carry no receipt at all. The server's clock is held,
// so the listener client's window on the retry's send never ends while the session's reply is
// written from inside it: that send answers only once the reply is done, however long it takes.
// Nothing here meets a take-over's failure, so no timer of the server's has to fire.
func TestReplyDuringAMentionRetrySendStillRecordsTheDeliveryReceipt(t *testing.T) {
	t.Parallel()
	var handler http.Handler
	answerTheSend := false
	replies := []int{}
	const sessions = `[{"session_id":"s1","title":"planner","capabilities":["steer"]}]`
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			writeSessionRecord(t, w, sessions, "s1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			if answerTheSend {
				var request struct {
					Payload string `json:"payload"`
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Errorf("decode mention send: %v", err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				var frame struct {
					Delivery struct {
						Attempt   int    `json:"attempt"`
						CommentID string `json:"comment_id"`
						Target    string `json:"target"`
					} `json:"delivery"`
				}
				if err := json.Unmarshal([]byte(request.Payload), &frame); err != nil {
					t.Errorf("decode mention delivery frame: %v", err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				reply := bearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+frame.Delivery.CommentID+"/reply", map[string]any{
					"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": frame.Delivery.Attempt,
					"target": frame.Delivery.Target, "body": "Answered before the retry's send returned.",
				})
				replies = append(replies, reply.Code)
			}
			_, _ = w.Write([]byte(`{"event_id":"mention-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	handler, database := newTargetedMessageHandlerOn(t, listener.URL, clocktest.Held())
	issue := createInteractionIssue(t, handler, "TEST", "Mention retry answered mid-send", "before")
	comment := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "The first send goes unanswered.", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	settledCommentDeliveries(t, database, comment.ID)

	// The retry opens attempt 2 beside the settled first one, and the session answers that
	// frame while the retry's send is still in flight.
	answerTheSend = true
	retry := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/deliveries", map[string]any{
		"delivery": "steer",
	}, "alice")
	if retry.Code != http.StatusCreated {
		t.Fatalf("retry the mention: status=%d body=%s", retry.Code, retry.Body.String())
	}
	if attempt := decodeBody[commentDeliveryRead](t, retry); attempt.Attempt != 2 {
		t.Fatalf("the retry took attempt %d, want a second attempt beside the first", attempt.Attempt)
	}
	if len(replies) != 1 || replies[0] != http.StatusCreated {
		t.Fatalf("the session's reply from inside the retry's send = %v, want exactly one 201", replies)
	}
	row := commentAttemptRow(t, database, comment.ID, "session:s1", 2)
	if !strings.HasPrefix(row, "sent//") || strings.HasPrefix(row, "sent///") {
		t.Fatalf("attempt 2 = %q, want the reply recorded against a sent attempt", row)
	}
	if receipts := commentDeliveryReceipts(t, database, comment.ID, "session:s1", 2); receipts != row {
		t.Fatalf("comment.delivery events for attempt 2 = %q, want the one receipt %q the answered row owes", receipts, row)
	}
}

// A sender that dies between its send and its settle leaves the attempt pending, and the session
// that frame reached has to be able to answer it still: the row names that session before the
// send, so the answer is accepted whether or not the sender ever comes back. The attempt's own
// receipt is owed by the sender that died and nobody else pays it, but the answer is not lost
// and the reply is not refused for the life of the comment.
//
// A client that gives up no longer strands the attempt - a request's own send outlives its
// connection - so the row a dead sender leaves is written here directly, and nothing in this
// process sends attempt 2: the listener takes the one send of the comment's creation, which the
// row checks once the session has answered.
func TestASessionAnswersAnAttemptStrandedBetweenItsSendAndItsSettle(t *testing.T) {
	t.Parallel()
	var sends atomic.Int32
	const sessions = `[{"session_id":"s1","title":"planner","capabilities":["steer"]}]`
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			writeSessionRecord(t, w, sessions, "s1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			sends.Add(1)
			_, _ = w.Write([]byte(`{"event_id":"mention-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	handler, database := newTargetedMessageHandler(t, listener.URL)
	issue := createInteractionIssue(t, handler, "TEST", "Mention stranded after its send", "before")
	comment := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "The retry's sender will not come back.", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	settledCommentDeliveries(t, database, comment.ID)

	// The retry's sender claimed attempt 2, named the session, sent the frame and died before its
	// settle. A client's giving up no longer strands a send (every delivery runs on a context its
	// client cannot cancel), so the dead process's row is written as it leaves it.
	if _, err := database.Pool.Exec(context.Background(), `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at)
		values ($1, 'session:s1', 2, 'steer', 's1', 'pending', now())
	`, comment.ID); err != nil {
		t.Fatalf("strand attempt 2: %v", err)
	}
	if stranded := commentAttemptRow(t, database, comment.ID, "session:s1", 2); stranded != "pending///s1" {
		t.Fatalf("attempt 2 = %q, want it left pending, naming the session its frame reached", stranded)
	}

	// The frame did reach the session, and it answers the attempt its sender abandoned.
	reply := bearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 2,
		"target": "session:s1", "body": "It arrived before that sender died.",
	})
	if reply.Code != http.StatusCreated {
		t.Fatalf("the recipient's reply to the stranded attempt: status=%d body=%s", reply.Code, reply.Body.String())
	}
	if row := commentAttemptRow(t, database, comment.ID, "session:s1", 2); !strings.HasPrefix(row, "sent//") || strings.HasPrefix(row, "sent///") {
		t.Fatalf("attempt 2 = %q, want the answer recorded against it", row)
	}
	if sent := sends.Load(); sent != 1 {
		t.Fatalf("the listener took %d sends, want the comment's one: attempt 2's answer was accepted with no send of it", sent)
	}
}

// A settle that reaches a session the store holds no node of makes that node, in the batch that
// appends its receipt and under that receipt (graphstore.QueueReached over graphstore.LatestEvent,
// completeCommentDelivery and completeMessageDelivery): the node row's source_event is the
// receipt's id, and so is that of each of its two base attribute tuples, since no tuple may be
// updated to learn its cause afterwards. The receipt is read off the event log, never off the node
// row, so each comparison is with the event the settle appended and not with the write itself, and
// this server runs no outbox, whose record of the same receipt would state the node too.
func TestASettledDeliveryStatesTheSessionNodeUnderItsReceipt(t *testing.T) {
	t.Parallel()
	const mentioned, targeted = "settle-states-a-mentioned-session", "settle-states-a-targeted-session"
	listener := newQueueingListener(t, map[string]fakeSession{
		mentioned: {title: "a mentioned session", capabilities: queuedModes},
		targeted:  {title: "a targeted session", capabilities: queuedModes},
	})
	handler, database := newTargetedMessageHandler(t, listener.url)
	issue := createInteractionIssue(t, handler, "SETTLE", "A settle states its session", "before")

	t.Run("comment mention", func(t *testing.T) {
		requireNoSessionNode(t, database, mentioned, "a session no write has reached")
		comment := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
			"body":     "Look at this when you can.",
			"mentions": []map[string]string{{"target": "session:" + mentioned}},
		}))
		attempts := settledCommentDeliveries(t, database, comment.ID)
		if len(attempts) != 1 || attempts[0].State != model.DeliveryStateSent ||
			attempts[0].SessionID == nil || *attempts[0].SessionID != mentioned {
			t.Fatalf("the mention's settled attempts = %#v, want one sent attempt pinned to %s", attempts, mentioned)
		}
		receipt := settleReceipt(t, database, "comment.delivery", "comment_id", comment.ID)
		requireSessionStatedUnder(t, database, mentioned, receipt)
	})

	t.Run("targeted message", func(t *testing.T) {
		requireNoSessionNode(t, database, targeted, "a session no write has reached")
		created := postAgentMessage(t, handler, targeted, map[string]any{"body": "Status?", "delivery": "aside"}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("direct message to %s: status=%d body=%s", targeted, created.Code, created.Body.String())
		}
		message := decodeBody[model.Message](t, created)
		if attempts := messageAttempts(t, database, message.ID); len(attempts) != 1 ||
			attempts[0].State != model.DeliveryStateSent || attempts[0].SessionID != targeted {
			t.Fatalf("the message's attempts = %#v, want one sent attempt pinned to %s", attempts, targeted)
		}
		receipt := settleReceipt(t, database, "message.delivery", "message_id", message.ID)
		requireSessionStatedUnder(t, database, targeted, receipt)
	})
}

// settleReceipt is the id of the one receipt of kind eventType whose payload names id under
// field: the event a delivery's settle appended for its one attempt.
func settleReceipt(t *testing.T, database *store.Store, eventType, field, id string) int64 {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select id from events where type = $1 and payload ->> $2 = $3 order by id`, eventType, field, id)
	if err != nil {
		t.Fatalf("read the %s receipts of %s: %v", eventType, id, err)
	}
	receipts, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatalf("read the %s receipts of %s: %v", eventType, id, err)
	}
	if len(receipts) != 1 {
		t.Fatalf("the log holds the %s receipts %v of %s, want the one its settle appended", eventType, receipts, id)
	}
	return receipts[0]
}

// requireSessionStatedUnder holds the node of session to the receipt that caused it: its node
// row's source_event is receipt, and each base attribute is stated by exactly one tuple, whose
// source_event is receipt too.
func requireSessionStatedUnder(t *testing.T, database *store.Store, session string, receipt int64) {
	t.Helper()
	ctx := context.Background()
	node, held, err := graphstore.ReadNode(ctx, database.Pool, graphstore.KindSession, session)
	if err != nil || !held {
		t.Fatalf("the store holds a node of %s after the settle: %t (err %v), want the one the settle made", session, held, err)
	}
	if node.SourceEvent != receipt {
		t.Errorf("the node row of %s names source_event %d, want the settle's receipt %d", session, node.SourceEvent, receipt)
	}
	for _, attribute := range []string{graphstore.AttributeVisibility, graphstore.AttributeState} {
		rows, err := database.Pool.Query(ctx, `
			select source_event from graph_tuples
			where from_kind = $1 and from_id = $2 and kind = $3 and to_kind = $4
			order by seq
		`, graphstore.KindSession, session, attribute, graphstore.KindValue)
		if err != nil {
			t.Fatalf("read the %s tuples of %s: %v", attribute, session, err)
		}
		causes, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			t.Fatalf("read the %s tuples of %s: %v", attribute, session, err)
		}
		if len(causes) != 1 || causes[0] != receipt {
			t.Errorf("%s states %s under the source_event %v, want exactly one tuple under the settle's receipt %d",
				session, attribute, causes, receipt)
		}
	}
}

// commentDeliveryReceipts is every comment.delivery event recorded for one attempt of one of a
// comment's mention targets, oldest first and pipe-separated, each rendered the way
// commentAttemptRow renders the row itself - the session the receipt names included, so a
// receipt that disagrees with its own row about who holds the frame fails wherever the two are
// compared.
func commentDeliveryReceipts(t *testing.T, database *store.Store, commentID, target string, attempt int) string {
	t.Helper()
	var receipts string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(string_agg(
			(payload ->> 'state') || '/' || coalesce(payload ->> 'error', '') || '/' ||
			coalesce(payload ->> 'reply_id', '') || '/' || coalesce(payload ->> 'session_id', ''),
			' | ' order by id
		), '')
		from events
		where type = 'comment.delivery' and payload ->> 'comment_id' = $1
		  and payload ->> 'target' = $2 and (payload ->> 'attempt')::int = $3
	`, commentID, target, attempt).Scan(&receipts); err != nil {
		t.Fatalf("read delivery receipts: %v", err)
	}
	return receipts
}

// awaitCommentDeliveryReceipts waits until the attempt carries a comment.delivery receipt - the
// mention sender appends it in its settle transaction, after the comment's create has answered -
// and returns the receipts as commentDeliveryReceipts renders them. Its one bound is the test
// binary's deadline (testwait.Until).
func awaitCommentDeliveryReceipts(t *testing.T, database *store.Store, commentID, target string, attempt int) string {
	t.Helper()
	what := fmt.Sprintf("a comment.delivery receipt on attempt %d of %s for %s", attempt, commentID, target)
	return testwait.Until(t, what, func() (string, bool) {
		receipts := commentDeliveryReceipts(t, database, commentID, target, attempt)
		return receipts, receipts != ""
	})
}

// commentAttemptRow renders one attempt of one of a comment's mention targets the way a receipt
// for it reads, so the two can be compared directly.
func commentAttemptRow(t *testing.T, database *store.Store, commentID, target string, attempt int) string {
	t.Helper()
	var row string
	if err := database.Pool.QueryRow(context.Background(), `
		select state || '/' || coalesce(error, '') || '/' || coalesce(reply_id::text, '') || '/' ||
			coalesce(session_id, '')
		from comment_deliveries where comment_id = $1 and target = $2 and attempt = $3
	`, commentID, target, attempt).Scan(&row); err != nil {
		t.Fatalf("read attempt row: %v", err)
	}
	return row
}
