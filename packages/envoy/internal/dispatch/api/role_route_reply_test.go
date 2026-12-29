package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type roleRouteListener struct {
	mu         sync.Mutex
	holders    map[string]string
	lapsed     map[string]bool
	successors map[string][]string
	principals map[string]string
	silent     bool
	pending    bool
	server     *httptest.Server
}

func newRoleRouteListener(t *testing.T) *roleRouteListener {
	t.Helper()
	listener := &roleRouteListener{holders: map[string]string{}, lapsed: map[string]bool{}, successors: map[string][]string{}, principals: map[string]string{}}
	listener.server = httptest.NewServer(http.HandlerFunc(listener.serve))
	testcleanup.Add(t, listener.server.Close)
	return listener
}

func (l *roleRouteListener) claim(role, session string, live bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.holders[role] = session
	l.lapsed[session] = !live
}

func (l *roleRouteListener) replace(previous, successor string) {
	l.replaceAs(previous, successor, "")
}

func (l *roleRouteListener) replaceAs(previous, successor, principal string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.successors[previous] = append(l.successors[previous], successor)
	l.principals[previous] = principal
}

func (l *roleRouteListener) silence() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.silent = true
}

func (l *roleRouteListener) hold() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pending = true
}

func (l *roleRouteListener) release() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pending = false
}

func (l *roleRouteListener) serve(w http.ResponseWriter, r *http.Request) {
	l.mu.Lock()
	defer l.mu.Unlock()
	record := func(session string) map[string]any {
		state := "live"
		if l.lapsed[session] {
			state = "unresponsive"
		}
		return map[string]any{"session_id": session, "title": session, "capabilities": []string{"btw", "steer", "aside"}, "state": state}
	}
	successorsOf, readsSuccessors := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/v1/sessions/"), "/successors")
	readsSuccessors = readsSuccessors && r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/sessions/")
	switch {
	case (readsSuccessors || r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/roles/")) && l.silent:
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":"envoy: the message bus did not answer: timeout"}`))
	case readsSuccessors && l.pending:
		_ = json.NewEncoder(w).Encode(map[string]any{"session_id": successorsOf, "successors": []string{}, "read_pending": true})
	case readsSuccessors:
		successors := append([]string{}, l.successors[successorsOf]...)
		_ = json.NewEncoder(w).Encode(map[string]any{"session_id": successorsOf, "principal": l.principals[successorsOf], "successors": successors})
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/roles/"):
		role := strings.TrimPrefix(r.URL.Path, "/v1/roles/")
		holder, claimed := l.holders[role]
		switch {
		case !claimed:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "no holder for role " + role, "reason": "unclaimed"})
		case l.lapsed[holder]:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error": "role " + role + " holder " + holder + " is unresponsive", "reason": "holder_lapsed",
				"holder": holder, "holder_state": "unresponsive", "claim_released": false,
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"role": role, "holder": holder, "title": holder, "capabilities": []string{"btw", "steer", "aside"}, "holder_state": "live",
			})
		}
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
		_ = json.NewEncoder(w).Encode(record(strings.TrimPrefix(r.URL.Path, "/v1/registry/")))
	case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
		rows := []map[string]any{}
		for session := range l.lapsed {
			rows = append(rows, record(session))
		}
		_ = json.NewEncoder(w).Encode(rows)
	case r.Method == http.MethodGet && r.URL.Path == "/v1/interests/":
		_, _ = w.Write([]byte(`[]`))
	case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
		var input struct {
			TargetSession  string `json:"target_session"`
			IdempotencyKey string `json:"idempotency_key"`
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"event_id": "envelope-" + input.IdempotencyKey, "recipient": input.TargetSession, "state": "connected",
		})
	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"not found"}`))
	}
}

type roleRouteReplies struct {
	listener *roleRouteListener
	handler  http.Handler
	database *store.Store
	issue    string
}

func newRoleRouteReplies(t *testing.T) *roleRouteReplies {
	t.Helper()
	return newRoleRouteRepliesTraced(t, nil)
}

func newRoleRouteRepliesTraced(t *testing.T, tracer pgx.QueryTracer) *roleRouteReplies {
	t.Helper()
	listener := newRoleRouteListener(t)
	handler, database, _ := newTestServer(t, testServerOptions{envoyURL: listener.server.URL, tracer: tracer, relay: true})
	issue := createInteractionIssue(t, handler, "TEST", "Replies to a role route", "before")
	return &roleRouteReplies{listener: listener, handler: handler, database: database, issue: issue.Key}
}

func (rig *roleRouteReplies) message(t *testing.T, role, holder, body string) model.Message {
	t.Helper()
	message := createIssueMessage(t, rig.handler, rig.issue, map[string]any{
		"body": body, "target": "role:" + role, "delivery": "steer",
	}, "alice")
	if settled := settledMessageDelivery(t, rig.database, message.ID, 1); settled.State != "sent" ||
		settled.SessionID != holder {
		t.Fatalf("the message to role:%s = %#v, want one attempt sent to %s", role, settled, holder)
	}
	return message
}

func (rig *roleRouteReplies) mention(t *testing.T, role, holder, body string) mentionedCommentRead {
	t.Helper()
	return rig.mentionOf(t, "role:"+role, holder, body)
}

func (rig *roleRouteReplies) mentionOf(t *testing.T, target, holder, body string) mentionedCommentRead {
	t.Helper()
	comment := decodeMentionedComment(t, postMentionedComment(t, rig.handler, rig.issue, map[string]any{
		"body": body, "delivery": "steer", "mentions": []map[string]any{{"target": target}},
	}))
	attempts := settledCommentDeliveries(t, rig.database, comment.ID)
	if len(attempts) != 1 || attempts[0].SessionID == nil || *attempts[0].SessionID != holder || attempts[0].State != "sent" {
		t.Fatalf("the mention of %s = %#v, want one attempt sent to %s", target, attempts, holder)
	}
	return comment
}

func (rig *roleRouteReplies) direct(t *testing.T, session, body string) model.Message {
	t.Helper()
	response := postAgentMessage(t, rig.handler, session, map[string]any{"body": body, "delivery": "steer"}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("a direct message to %s: status=%d body=%s", session, response.Code, response.Body.String())
	}
	message := decodeBody[model.Message](t, response)
	if got := settledMessageDelivery(t, rig.database, message.ID, 1); got.SessionID != session || got.State != "sent" {
		t.Fatalf("the direct message to %s = %#v, want one attempt sent to it", session, got)
	}
	return message
}

func newRoleRouteRepliesPending(t *testing.T) *roleRouteReplies {
	t.Helper()
	listener := newRoleRouteListener(t)
	handler, database, _ := newTestServer(t, testServerOptions{envoyURL: listener.server.URL})
	issue := createInteractionIssue(t, handler, "TEST", "Replies before the relay names a session", "before")
	return &roleRouteReplies{listener: listener, handler: handler, database: database, issue: issue.Key}
}

func (rig *roleRouteReplies) pendingMention(t *testing.T, target, body string) mentionedCommentRead {
	t.Helper()
	comment := decodeMentionedComment(t, postMentionedComment(t, rig.handler, rig.issue, map[string]any{
		"body": body, "delivery": "steer", "mentions": []map[string]any{{"target": target}},
	}))
	if session, state, _ := rig.commentAttempt(t, comment); session != nil || state != "pending" {
		t.Fatalf("the mention of %s = session %v in state %s, want attempt 1 pending and naming no session",
			target, session, state)
	}
	return comment
}

func (rig *roleRouteReplies) pendingDirect(t *testing.T, session, body string) model.Message {
	t.Helper()
	response := postAgentMessage(t, rig.handler, session, map[string]any{"body": body, "delivery": "steer"}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("a direct message to %s: status=%d body=%s", session, response.Code, response.Body.String())
	}
	message := decodeBody[model.Message](t, response)
	if got := message.Deliveries; len(got) != 1 || got[0].SessionID != "" || got[0].State != "pending" {
		t.Fatalf("the direct message to %s = %#v, want attempt 1 pending and naming no session", session, got)
	}
	return message
}

func (rig *roleRouteReplies) replyMessage(t *testing.T, message model.Message, session string, reply map[string]any, followUp bool) *httptest.ResponseRecorder {
	t.Helper()
	reply["actor"] = map[string]any{"kind": "session", "id": session}
	reply["attempt"] = 1
	path := "/api/v1/messages/" + message.ID + "/reply"
	if followUp {
		path += "?follow_up=true"
	}
	return bearerRequest(t, rig.handler, http.MethodPost, path, reply)
}

func (rig *roleRouteReplies) replyComment(t *testing.T, comment mentionedCommentRead, session string, reply map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	reply["actor"] = map[string]any{"kind": "session", "id": session}
	reply["attempt"] = 1
	return bearerRequest(t, rig.handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/reply", reply)
}

func (rig *roleRouteReplies) messageAttempt(t *testing.T, message model.Message) (session, state string, replyID *string) {
	t.Helper()
	if err := rig.database.Pool.QueryRow(context.Background(), `
		select session_id, state, reply_id::text from message_deliveries where message_id = $1 and attempt = 1
	`, message.ID).Scan(&session, &state, &replyID); err != nil {
		t.Fatalf("read attempt 1 of message %s: %v", message.ID, err)
	}
	return session, state, replyID
}

func (rig *roleRouteReplies) commentAttempt(t *testing.T, comment mentionedCommentRead) (session *string, state string, replyID *string) {
	t.Helper()
	if err := rig.database.Pool.QueryRow(context.Background(), `
		select session_id, state, reply_id::text from comment_deliveries where comment_id = $1 and attempt = 1
	`, comment.ID).Scan(&session, &state, &replyID); err != nil {
		t.Fatalf("read attempt 1 of comment %s: %v", comment.ID, err)
	}
	return session, state, replyID
}

func replyRefused(t *testing.T, what string, response *httptest.ResponseRecorder) {
	t.Helper()
	if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), `"code":"REPLY_FORBIDDEN"`) {
		t.Fatalf("%s: status=%d body=%s, want 403 REPLY_FORBIDDEN", what, response.Code, response.Body.String())
	}
}

type roleRouteMessageReply struct {
	ID        string      `json:"id"`
	Body      string      `json:"body"`
	Author    model.Actor `json:"author"`
	InReplyTo *string     `json:"in_reply_to"`
	Duplicate bool        `json:"duplicate"`
}

type roleRouteCommentReply struct {
	ID      string      `json:"id"`
	Body    string      `json:"body"`
	Author  model.Actor `json:"author"`
	ReplyTo *string     `json:"reply_to"`
}

// Dispatch delivers a message and a mention for a route to role R to the session R's claim names
// when it sends, holder A. A reply to that attempt, and an error callback on it, are accepted
// from A, and from the session R's claim names at reply time while that session is live: a
// different session, B, that took R from A answers what A never read. The attempt's first stored
// reply stays its reply, and a later one is answered as the reply routes answer a second reply
// today. Any other session, and R's holder while it is not live, is refused 403 REPLY_FORBIDDEN.
// The rows are those of the check c-dispatch-role-route that the reply routes decide: (1), (3)
// and (4). Rows (2), (5) and (6) are TestADispatchMessageForARoleReachesTheSessionThatTakesTheRole
// in cmd/listener, which runs the real listener.
// If this test fails because it is brittle, delete it.
func TestAReplyToARoleRouteAttemptComesFromTheRolesHolder(t *testing.T) {
	t.Parallel()
	const holderA, holderB, other = "ses_role_a", "ses_role_b", "ses_role_other"

	t.Run("(1) a different session takes R: its reply and its error callback are accepted", func(t *testing.T) {
		rig := newRoleRouteReplies(t)
		const role = "reply-takeover"
		rig.listener.claim(role, holderA, true)
		answered := rig.message(t, role, holderA, "Which release carries the fix?")
		failed := rig.message(t, role, holderA, "Can you run the migration?")
		answeredMention := rig.mention(t, role, holderA, "Please review the plan.")
		failedMention := rig.mention(t, role, holderA, "Please rerun the tests.")
		rig.listener.claim(role, holderB, true)

		reply := rig.replyMessage(t, answered, holderB, map[string]any{"body": "Release 4 carries it."}, false)
		if reply.Code != http.StatusCreated {
			t.Fatalf("the new holder's reply to the message: status=%d body=%s, want 201", reply.Code, reply.Body.String())
		}
		if stored := decodeBody[roleRouteMessageReply](t, reply); stored.Author.ID != holderB || stored.Body != "Release 4 carries it." {
			t.Fatalf("the new holder's reply = %+v, want B's body authored by %s", stored, holderB)
		}
		if session, state, replyID := rig.messageAttempt(t, answered); session != holderA || state != "sent" || replyID == nil {
			t.Fatalf("the answered attempt = session %s state %s reply %v, want A's attempt, sent, with B's reply", session, state, replyID)
		}
		callback := rig.replyMessage(t, failed, holderB, map[string]any{"error": "No migration tool on this host"}, false)
		if callback.Code != http.StatusOK {
			t.Fatalf("the new holder's error callback on the message: status=%d body=%s, want 200", callback.Code, callback.Body.String())
		}
		if attempt := decodeBody[model.MessageDelivery](t, callback); attempt.State != "failed" || attempt.Error == nil || *attempt.Error != "No migration tool on this host" {
			t.Fatalf("the message attempt after the new holder's error callback = %+v, want failed with its error", attempt)
		}

		mentionReply := rig.replyComment(t, answeredMention, holderB, map[string]any{"body": "The plan holds."})
		if mentionReply.Code != http.StatusCreated {
			t.Fatalf("the new holder's reply to the mention: status=%d body=%s, want 201", mentionReply.Code, mentionReply.Body.String())
		}
		if stored := decodeBody[roleRouteCommentReply](t, mentionReply); stored.Author.ID != holderB || stored.ReplyTo == nil || *stored.ReplyTo != answeredMention.ID {
			t.Fatalf("the new holder's reply to the mention = %+v, want B's reply under %s", stored, answeredMention.ID)
		}
		mentionCallback := rig.replyComment(t, failedMention, holderB, map[string]any{"error": "The test runner is down"})
		if mentionCallback.Code != http.StatusOK {
			t.Fatalf("the new holder's error callback on the mention: status=%d body=%s, want 200", mentionCallback.Code, mentionCallback.Body.String())
		}
		if _, state, _ := rig.commentAttempt(t, failedMention); state != "failed" {
			t.Fatalf("the mention attempt after the new holder's error callback is %s, want failed", state)
		}
	})

	t.Run("(3) the previous holder replied first: the attempt keeps that reply and the second is answered as today", func(t *testing.T) {
		rig := newRoleRouteReplies(t)
		const role = "reply-first-kept"
		rig.listener.claim(role, holderA, true)
		message := rig.message(t, role, holderA, "Is the index rebuilt?")
		comment := rig.mention(t, role, holderA, "Is the backfill done?")

		first := rig.replyMessage(t, message, holderA, map[string]any{"body": "Rebuilt at noon."}, false)
		if first.Code != http.StatusCreated {
			t.Fatalf("the previous holder's reply: status=%d body=%s", first.Code, first.Body.String())
		}
		firstReply := decodeBody[roleRouteMessageReply](t, first)
		firstMention := rig.replyComment(t, comment, holderA, map[string]any{"body": "Done on Tuesday."})
		if firstMention.Code != http.StatusCreated {
			t.Fatalf("the previous holder's mention reply: status=%d body=%s", firstMention.Code, firstMention.Body.String())
		}
		firstMentionReply := decodeBody[roleRouteCommentReply](t, firstMention)
		rig.listener.claim(role, holderB, true)

		second := rig.replyMessage(t, message, holderB, map[string]any{"body": "Not rebuilt yet."}, false)
		if second.Code != http.StatusOK {
			t.Fatalf("the new holder's second reply: status=%d body=%s, want 200 with the stored reply", second.Code, second.Body.String())
		}
		if stored := decodeBody[roleRouteMessageReply](t, second); stored.ID != firstReply.ID || stored.Author.ID != holderA || stored.Body != "Rebuilt at noon." || !stored.Duplicate {
			t.Fatalf("the second reply's answer = %+v, want the first reply, A's, as a duplicate", stored)
		}
		followUp := rig.replyMessage(t, message, holderB, map[string]any{"body": "Rebuilt again after the restore."}, true)
		if followUp.Code != http.StatusCreated {
			t.Fatalf("the new holder's follow-up: status=%d body=%s, want 201", followUp.Code, followUp.Body.String())
		}
		posted := decodeBody[roleRouteMessageReply](t, followUp)
		if posted.Author.ID != holderB || posted.InReplyTo == nil || *posted.InReplyTo != firstReply.ID {
			t.Fatalf("the follow-up = %+v, want B's message under the first reply %s", posted, firstReply.ID)
		}
		resent := rig.replyMessage(t, message, holderB, map[string]any{"body": "Rebuilt again after the restore."}, true)
		if resent.Code != http.StatusOK || decodeBody[roleRouteMessageReply](t, resent).ID != posted.ID {
			t.Fatalf("a retry of the posted follow-up: status=%d body=%s, want 200 with the follow-up %s", resent.Code, resent.Body.String(), posted.ID)
		}
		if session, _, replyID := rig.messageAttempt(t, message); session != holderA || replyID == nil || *replyID != firstReply.ID {
			t.Fatalf("the attempt = session %s reply %v, want A's attempt keeping its first reply %s", session, replyID, firstReply.ID)
		}

		secondMention := rig.replyComment(t, comment, holderB, map[string]any{"body": "Not done."})
		if secondMention.Code != http.StatusOK {
			t.Fatalf("the new holder's second mention reply: status=%d body=%s, want 200 with the stored reply", secondMention.Code, secondMention.Body.String())
		}
		if stored := decodeBody[roleRouteCommentReply](t, secondMention); stored.ID != firstMentionReply.ID || stored.Author.ID != holderA || stored.Body != "Done on Tuesday." {
			t.Fatalf("the second mention reply's answer = %+v, want the first reply, A's", stored)
		}
		if session, _, replyID := rig.commentAttempt(t, comment); session == nil || *session != holderA || replyID == nil || *replyID != firstMentionReply.ID {
			t.Fatalf("the mention attempt = session %v reply %v, want A's attempt keeping its first reply %s", session, replyID, firstMentionReply.ID)
		}
	})

	t.Run("(4) a session neither the attempt nor R's claim names is refused, and so is R's holder while it is not live", func(t *testing.T) {
		rig := newRoleRouteReplies(t)
		const role = "reply-refused"
		rig.listener.claim(role, holderA, true)
		message := rig.message(t, role, holderA, "Who owns the deploy?")
		comment := rig.mention(t, role, holderA, "Who owns the rollback?")
		rig.listener.claim(role, holderB, true)

		replyRefused(t, "a reply to the message from a session nothing names", rig.replyMessage(t, message, other, map[string]any{"body": "I do."}, false))
		replyRefused(t, "an error callback on the message from a session nothing names", rig.replyMessage(t, message, other, map[string]any{"error": "no"}, false))
		replyRefused(t, "a reply to the mention from a session nothing names", rig.replyComment(t, comment, other, map[string]any{"body": "I do."}))
		replyRefused(t, "an error callback on the mention from a session nothing names", rig.replyComment(t, comment, other, map[string]any{"error": "no"}))

		rig.listener.claim(role, holderB, false)
		replyRefused(t, "a reply to the message from R's holder while it is not live", rig.replyMessage(t, message, holderB, map[string]any{"body": "I do."}, false))
		replyRefused(t, "a reply to the mention from R's holder while it is not live", rig.replyComment(t, comment, holderB, map[string]any{"body": "I do."}))
		if _, state, replyID := rig.messageAttempt(t, message); state != "sent" || replyID != nil {
			t.Fatalf("the message attempt after the refusals = %s with reply %v, want sent and unanswered", state, replyID)
		}
		if _, state, replyID := rig.commentAttempt(t, comment); state != "sent" || replyID != nil {
			t.Fatalf("the mention attempt after the refusals = %s with reply %v, want sent and unanswered", state, replyID)
		}
	})
}

// Whether a session the attempt does not name holds the role is the listener's to say, so a role
// lookup the listener does not answer is a 503 ENVOY_UNAVAILABLE the reply's host can make again,
// never a refusal that ends a reply the role's holder may well be entitled to. The session the
// attempt names is answered as ever, with no lookup at all.
func TestAReplyWhoseRoleHolderTheListenerDoesNotNameIsAskedAgain(t *testing.T) {
	t.Parallel()
	rig := newRoleRouteReplies(t)
	const role = "reply-unanswered"
	rig.listener.claim(role, "ses_role_a", true)
	message := rig.message(t, role, "ses_role_a", "Is the cache warm?")
	comment := rig.mention(t, role, "ses_role_a", "Is the queue drained?")
	rig.listener.claim(role, "ses_role_b", true)
	rig.listener.mu.Lock()
	rig.listener.silent = true
	rig.listener.mu.Unlock()

	for what, response := range map[string]*httptest.ResponseRecorder{
		"the message": rig.replyMessage(t, message, "ses_role_b", map[string]any{"body": "Warm."}, false),
		"the mention": rig.replyComment(t, comment, "ses_role_b", map[string]any{"body": "Drained."}),
	} {
		if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), `"code":"ENVOY_UNAVAILABLE"`) {
			t.Fatalf("the role's holder's reply to %s with the lookup unanswered: status=%d body=%s, want 503 ENVOY_UNAVAILABLE", what, response.Code, response.Body.String())
		}
	}
	if answered := rig.replyMessage(t, message, "ses_role_a", map[string]any{"body": "Warm, says A."}, false); answered.Code != http.StatusCreated {
		t.Fatalf("the attempt's own session's reply with the lookup unanswered: status=%d body=%s, want 201", answered.Code, answered.Body.String())
	}
}

func TestSuccessorDirectReplyNamesThePersonWhoseInboxReceivesIt(t *testing.T) {
	t.Parallel()
	listener := newRoleRouteListener(t)
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.server.URL, relay: true})
	served.deps.ResolveWriteDestinations = func(ctx context.Context, envoy func() context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		return outbox.SelectWriteDestinations(ctx, envoy, outbox.Deps{Store: database}, ids)
	}
	rootResponse := postAgentMessage(t, handler, "original", map[string]any{
		"body": "Which release?", "delivery": "steer",
	}, "alice")
	if rootResponse.Code != http.StatusCreated {
		t.Fatalf("direct message: %d %s", rootResponse.Code, rootResponse.Body.String())
	}
	root := decodeBody[model.Message](t, rootResponse)
	listener.replace("original", "successor")
	response := bearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+root.ID+"/reply", map[string]any{
		"body": "The next release.", "attempt": 1, "actor": map[string]any{"kind": "session", "id": "successor"},
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("successor reply: %d %s", response.Code, response.Body.String())
	}
	var written struct {
		model.Message
		Recipients model.WriteRecipients `json:"write_recipients"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &written); err != nil {
		t.Fatal(err)
	}
	if !written.Recipients.Known || !slices.ContainsFunc(written.Recipients.Items, func(item model.WriteRecipient) bool {
		return item.Kind == "person" && item.ID == "alice" && item.State == "inbox"
	}) {
		t.Errorf("successor reply audience = %#v, want alice in the Inbox", written.Recipients)
	}
	row := replyRow(t, getMyReplies(t, handler, "alice", "?kind=agent&state=inbox"), root.ID)
	if row.Reply.ID != written.ID || !row.Unread {
		t.Errorf("Inbox row = %#v, want unread successor reply %s", row, written.ID)
	}
}

// A person's direct message to session A, and a mention of A, go to A. A claim that named A as the
// session it replaces has the listener copy what A had not read to the claimant, B, each copy
// keeping A's attempt, so B answers that attempt: its reply and its error callback are accepted
// while the listener names B among A's successors (GET /v1/sessions/<A>/successors), and the
// attempt keeps A as its session and B's reply as its reply. A session the listener names for no
// session, and one it names as the successor of another session, are refused 403
// REPLY_FORBIDDEN, and so is B while the listener does not name it. A successor read the listener
// does not answer is a 503 ENVOY_UNAVAILABLE the reply's host can make again, and A's own reply is
// answered as ever, with no read at all.
// If this test fails because it is brittle, delete it.
func TestAReplyToADirectMessageComesFromTheSessionThatReplacedItsRecipient(t *testing.T) {
	t.Parallel()
	const replaced, successor, other = "ses_handover_a", "ses_handover_b", "ses_handover_other"

	t.Run("(a) the session that replaced the recipient answers its direct message and its mention", func(t *testing.T) {
		rig := newRoleRouteReplies(t)
		answered := rig.direct(t, replaced, "Which release carries the fix?")
		failed := rig.direct(t, replaced, "Can you run the migration?")
		mention := rig.mentionOf(t, "session:"+replaced, replaced, "Please review the plan.")
		rig.listener.replace(replaced, successor)

		reply := rig.replyMessage(t, answered, successor, map[string]any{"body": "Release 4 carries it."}, false)
		if reply.Code != http.StatusCreated {
			t.Fatalf("the successor's reply to the direct message: status=%d body=%s, want 201", reply.Code, reply.Body.String())
		}
		if stored := decodeBody[roleRouteMessageReply](t, reply); stored.Author.ID != successor || stored.Body != "Release 4 carries it." {
			t.Fatalf("the successor's reply = %+v, want its body authored by %s", stored, successor)
		}
		if session, state, replyID := rig.messageAttempt(t, answered); session != replaced || state != "sent" || replyID == nil {
			t.Fatalf("the answered attempt = session %s state %s reply %v, want A's attempt, sent, with B's reply", session, state, replyID)
		}
		callback := rig.replyMessage(t, failed, successor, map[string]any{"error": "No migration tool on this host"}, false)
		if callback.Code != http.StatusOK {
			t.Fatalf("the successor's error callback on the direct message: status=%d body=%s, want 200", callback.Code, callback.Body.String())
		}
		if attempt := decodeBody[model.MessageDelivery](t, callback); attempt.State != "failed" {
			t.Fatalf("the attempt after the successor's error callback = %+v, want failed", attempt)
		}

		mentionReply := rig.replyComment(t, mention, successor, map[string]any{"body": "The plan holds."})
		if mentionReply.Code != http.StatusCreated {
			t.Fatalf("the successor's reply to the mention: status=%d body=%s, want 201", mentionReply.Code, mentionReply.Body.String())
		}
		if stored := decodeBody[roleRouteCommentReply](t, mentionReply); stored.Author.ID != successor || stored.ReplyTo == nil || *stored.ReplyTo != mention.ID {
			t.Fatalf("the successor's reply to the mention = %+v, want B's reply under %s", stored, mention.ID)
		}
		if session, _, replyID := rig.commentAttempt(t, mention); session == nil || *session != replaced || replyID == nil {
			t.Fatalf("the mention's attempt = session %v reply %v, want A's attempt with B's reply", session, replyID)
		}
	})

	t.Run("(b) a session the listener does not name as the recipient's successor is refused", func(t *testing.T) {
		rig := newRoleRouteReplies(t)
		message := rig.direct(t, replaced, "Who owns the deploy?")
		mention := rig.mentionOf(t, "session:"+replaced, replaced, "Who owns the rollback?")
		replyRefused(t, "the successor's reply before the listener names it", rig.replyMessage(t, message, successor, map[string]any{"body": "I do."}, false))
		rig.listener.replace(replaced, successor)
		rig.listener.replace("ses_handover_elsewhere", other)

		replyRefused(t, "a reply to the direct message from a session nothing names", rig.replyMessage(t, message, other, map[string]any{"body": "I do."}, false))
		replyRefused(t, "an error callback on the direct message from a session nothing names", rig.replyMessage(t, message, other, map[string]any{"error": "no"}, false))
		replyRefused(t, "a reply to the mention from a session nothing names", rig.replyComment(t, mention, other, map[string]any{"body": "I do."}))
		if _, state, replyID := rig.messageAttempt(t, message); state != "sent" || replyID != nil {
			t.Fatalf("the direct message's attempt after the refusals = %s with reply %v, want sent and unanswered", state, replyID)
		}
		if _, state, replyID := rig.commentAttempt(t, mention); state != "sent" || replyID != nil {
			t.Fatalf("the mention's attempt after the refusals = %s with reply %v, want sent and unanswered", state, replyID)
		}
	})

	t.Run("(c) a successor read the listener does not answer is asked again", func(t *testing.T) {
		rig := newRoleRouteReplies(t)
		message := rig.direct(t, replaced, "Is the cache warm?")
		mention := rig.mentionOf(t, "session:"+replaced, replaced, "Is the queue drained?")
		rig.listener.replace(replaced, successor)
		rig.listener.silence()

		for what, response := range map[string]*httptest.ResponseRecorder{
			"the direct message": rig.replyMessage(t, message, successor, map[string]any{"body": "Warm."}, false),
			"the mention":        rig.replyComment(t, mention, successor, map[string]any{"body": "Drained."}),
		} {
			if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), `"code":"ENVOY_UNAVAILABLE"`) {
				t.Fatalf("the successor's reply to %s with the read unanswered: status=%d body=%s, want 503 ENVOY_UNAVAILABLE", what, response.Code, response.Body.String())
			}
		}
		if answered := rig.replyMessage(t, message, replaced, map[string]any{"body": "Warm, says A."}, false); answered.Code != http.StatusCreated {
			t.Fatalf("the attempt's own session's reply with the read unanswered: status=%d body=%s, want 201", answered.Code, answered.Body.String())
		}
	})

	t.Run("(d) a successor read the listener answers as pending is asked again", func(t *testing.T) {
		rig := newRoleRouteReplies(t)
		message := rig.direct(t, replaced, "Is the index rebuilt?")
		rig.listener.replace(replaced, successor)
		rig.listener.hold()

		read := func() *httptest.ResponseRecorder {
			return bearerRequest(t, rig.handler, http.MethodGet, "/api/v1/messages/"+message.ID+"?session="+successor, nil)
		}
		for what, response := range map[string]*httptest.ResponseRecorder{
			"the successor's reply to the direct message": rig.replyMessage(t, message, successor, map[string]any{"body": "Rebuilt."}, false),
			"the successor's read of the direct thread":   read(),
		} {
			if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), `"code":"ENVOY_UNAVAILABLE"`) {
				t.Fatalf("%s with the successor read pending: status=%d body=%s, want 503 ENVOY_UNAVAILABLE, never a refusal", what, response.Code, response.Body.String())
			}
		}
		if _, state, replyID := rig.messageAttempt(t, message); state != "sent" || replyID != nil {
			t.Fatalf("the attempt while the read is pending = %s with reply %v, want sent and unanswered", state, replyID)
		}

		rig.listener.release()
		if response := read(); response.Code != http.StatusOK {
			t.Fatalf("the successor's read of the direct thread once the listener answers: status=%d body=%s, want 200", response.Code, response.Body.String())
		}
	})
}

// A successor answers the replaced session's delivery only on a credential that acts for the
// principal the listener names the successors for (actsForSuccessorPrincipal), in the form that
// names the token's kind and scope (ciphertoken.Caller.Principal): the listener names them by the
// records of the sessions' last registrations, and a session run on another principal's broker
// token before a registration records that may not answer the earlier principal's deliveries. A
// person's direct message goes to session A; the listener names B as A's successor for one
// principal; B replies under a broker token that proves B and acts for a principal of its own.
// Each case row - a token acting for another person, for a service, or for the same person on a
// project an operator's entry names, which is an agent's and not the person's own - is refused 403
// REPLY_FORBIDDEN and leaves the attempt unanswered, and fails where Dispatch takes the listener's
// list alone, or compares the token's person alone. Each control is accepted: a token acting for
// the person, the service, or the project entry the listener names, and the shared agent token,
// which proves no session and may name A itself, and so is asked nothing more.
func TestASuccessorsReplyIsHeldToThePrincipalTheListenerNamesIt(t *testing.T) {
	t.Parallel()
	listener := newRoleRouteListener(t)
	brokered := newBrokerTokenRigOn(t, testServerOptions{envoyURL: listener.server.URL, relay: true})
	rig := &roleRouteReplies{listener: listener, handler: brokered.handler, database: brokered.database}
	personToken := func(person string) func(string) ciphertoken.Introspection {
		return func(jkt string) ciphertoken.Introspection {
			answer := personScopedTokenAnswer(jkt)
			answer.Person = person
			return answer
		}
	}
	entryNoProjectToken := func(jkt string) ciphertoken.Introspection {
		answer := liveNamedToken(jkt)
		answer.Projects = nil
		return answer
	}
	personPodToken := func(jkt string) ciphertoken.Introspection {
		answer := personScopedTokenAnswer(jkt)
		answer.Projects = []string{brokerTestProject}
		return answer
	}
	const (
		alice        = "person:" + brokerTestPerson
		aliceOnEntry = "named:" + brokerTestProject + ":" + brokerTestPerson
		account      = "service:" + brokerTestAccount
	)
	for i, row := range []struct {
		name              string
		named             string
		answer            func(jkt string) ciphertoken.Introspection
		shared, forbidden bool
	}{
		{name: "case: the successor's token acts for another person", named: alice, answer: personToken("bob"), forbidden: true},
		{name: "case: the successor's token acts for a service", named: alice, answer: personlessAccountToken, forbidden: true},
		{name: "case: the successor's token is a project entry's acting for the person whose own session the listener names", named: alice, answer: liveNamedToken, forbidden: true},
		{name: "case: the successor's token is an entry's naming the person and no project, whose box session the listener names", named: alice, answer: entryNoProjectToken, forbidden: true},
		{name: "control: the successor's token acts for the person the listener names", named: alice, answer: personToken(brokerTestPerson)},
		{name: "control: the successor is the person's pod, whose token acts as the person whose box session the listener names", named: alice, answer: personPodToken},
		{name: "control: the successor's token acts for the service the listener names", named: account, answer: personlessAccountToken},
		{name: "control: the successor's token is the project entry's the listener names", named: aliceOnEntry, answer: liveNamedToken},
		{name: "control: the shared agent token, which proves no session", named: alice, shared: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			replaced, successor := fmt.Sprintf("ses_principal_a%d", i), fmt.Sprintf("ses_principal_b%d", i)
			message := rig.direct(t, replaced, "Which release carries the fix?")
			listener.replaceAs(replaced, successor, row.named)
			body := map[string]any{"actor": map[string]any{"kind": "session", "id": successor}, "attempt": 1, "body": "Release 4 carries it."}
			path := "/api/v1/messages/" + message.ID + "/reply"
			var reply *httptest.ResponseRecorder
			if row.shared {
				reply = bearerRequest(t, rig.handler, http.MethodPost, path, body)
			} else {
				caller := newBrokerCaller(t)
				token := fmt.Sprintf("a-token-of-%s-row-%d", successor, i)
				answer := row.answer(caller.jkt)
				answer.Session = successor
				brokered.broker.Says(token, answer)
				reply = brokered.serve(caller.presenting(t, http.MethodPost, path, token, body))
			}
			if row.forbidden {
				replyRefused(t, "the successor's reply on a token of another principal", reply)
				if _, state, replyID := rig.messageAttempt(t, message); state != "sent" || replyID != nil {
					t.Fatalf("the attempt after the refusal = %s with reply %v, want sent and unanswered", state, replyID)
				}
				return
			}
			if reply.Code != http.StatusCreated {
				t.Fatalf("the successor's reply: status=%d body=%s, want 201", reply.Code, reply.Body.String())
			}
			if session, _, replyID := rig.messageAttempt(t, message); session != replaced || replyID == nil {
				t.Fatalf("the answered attempt = session %s reply %v, want A's attempt with B's reply", session, replyID)
			}
		})
	}
}

func TestAnAuthorizedControllerCanReadItsRoleCommentAfterTheAttemptSettles(t *testing.T) {
	t.Parallel()
	listener := newRoleRouteListener(t)
	brokered := newBrokerTokenRigOn(t, testServerOptions{envoyURL: listener.server.URL})
	fixture := seedProject(t, brokered, brokerTestProject, "Controller request list")
	rig := &roleRouteReplies{listener: listener, handler: brokered.handler, database: brokered.database, issue: fixture.issue}
	const role, original, current = "legion-brk-controller", "ses_role_original", "ses_role_replacement"
	listener.claim(role, original, true)
	comment := rig.mention(t, role, original, "Please check the board.")
	listener.claim(role, current, true)

	caller := newBrokerCaller(t)
	const token = "controller-replacement-token"
	answer := liveNamedToken(caller.jkt)
	answer.Session = current
	brokered.broker.Says(token, answer)
	path := "/api/v1/comments/" + comment.ID + "?" + (url.Values{
		"delivery_session": {current}, "delivery_target": {"role:" + role}, "delivery_attempt": {"1"},
	}).Encode()

	setState := func(state string) {
		t.Helper()
		if _, err := brokered.database.Pool.Exec(context.Background(), `
			update comment_deliveries set state = $1 where comment_id = $2 and attempt = 1`, state, comment.ID); err != nil {
			t.Fatal(err)
		}
	}
	setState("pending")
	pending := brokered.serve(caller.presenting(t, http.MethodGet, path, token, nil))
	if pending.Code != http.StatusServiceUnavailable {
		t.Errorf("the controller's read during settlement returned %d, want a retryable 503", pending.Code)
	}

	setState("sent")
	notRecorded := brokered.serve(caller.presenting(t, http.MethodGet, path, token, nil))
	if notRecorded.Code != http.StatusServiceUnavailable {
		t.Errorf("the controller's read before the handover record returned %d, want a retryable 503", notRecorded.Code)
	}

	listener.claim(role, "ses_role_later", true)
	moved := brokered.serve(caller.presenting(t, http.MethodGet, path, token, nil))
	if moved.Code != http.StatusServiceUnavailable {
		t.Errorf("the controller's read during a second claim returned %d, want a retryable 503", moved.Code)
	}
	listener.claim(role, current, true)
	listener.replaceAs(original, current, "named:"+brokerTestProject+":"+brokerTestPerson)
	ready := brokered.serve(caller.presenting(t, http.MethodGet, path, token, nil))
	if ready.Code != http.StatusOK {
		t.Fatalf("the controller's read after settlement returned %d: %s", ready.Code, ready.Body)
	}
	read := decodeBody[commentRead](t, ready)
	if read.ReplacedSession != original || len(read.Comment.Deliveries) != 1 ||
		read.Comment.Deliveries[0].SessionID == nil || *read.Comment.Deliveries[0].SessionID != original {
		t.Fatalf("read named predecessor %q and deliveries %+v, want the original recipient %s", read.ReplacedSession, read.Comment.Deliveries, original)
	}
}

type routeReadFault struct{ armed atomic.Bool }

func (f *routeReadFault) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	read := strings.Contains(data.SQL, "from messages m left join message_deliveries d") ||
		strings.Contains(data.SQL, "from comment_mentions m\n\t\tleft join comment_deliveries d")
	if !f.armed.Load() || !read {
		return ctx
	}
	ended, cancel := context.WithCancel(ctx)
	cancel()
	return ended
}

func (*routeReadFault) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// A reply from the role's live holder, to an attempt that names another session, needs the read of
// the attempt's route and session before the listener is asked. A read that fails says nothing of
// who may answer, so the reply is answered 500 and stores nothing, never refused 403
// REPLY_FORBIDDEN: the holder's host makes the reply again. The control is the same two replies
// once the read answers, which are accepted, so the 500 comes from the failed read alone.
func TestAReplyWhoseRouteReadFailsIsNotRefused(t *testing.T) {
	t.Parallel()
	fault := &routeReadFault{}
	rig := newRoleRouteRepliesTraced(t, fault)
	const role = "reply-read-fails"
	rig.listener.claim(role, "ses_role_a", true)
	message := rig.message(t, role, "ses_role_a", "Is the index rebuilt?")
	comment := rig.mention(t, role, "ses_role_a", "Is the backfill done?")
	rig.listener.claim(role, "ses_role_b", true)

	fault.armed.Store(true)
	for what, response := range map[string]*httptest.ResponseRecorder{
		"the message": rig.replyMessage(t, message, "ses_role_b", map[string]any{"body": "Rebuilt."}, false),
		"the mention": rig.replyComment(t, comment, "ses_role_b", map[string]any{"body": "Done."}),
	} {
		if response.Code != http.StatusInternalServerError || strings.Contains(response.Body.String(), "REPLY_FORBIDDEN") {
			t.Fatalf("the role's live holder's reply to %s while the route read fails: status=%d body=%s, want 500 and no refusal", what, response.Code, response.Body.String())
		}
	}
	if _, _, replyID := rig.messageAttempt(t, message); replyID != nil {
		t.Fatalf("the message's attempt has reply %s after a reply answered 500; want none", *replyID)
	}
	if _, _, replyID := rig.commentAttempt(t, comment); replyID != nil {
		t.Fatalf("the mention's attempt has reply %s after a reply answered 500; want none", *replyID)
	}

	fault.armed.Store(false)
	if response := rig.replyMessage(t, message, "ses_role_b", map[string]any{"body": "Rebuilt."}, false); response.Code != http.StatusCreated {
		t.Fatalf("control: the same reply to the message once the read answers: status=%d body=%s, want 201", response.Code, response.Body.String())
	}
	if response := rig.replyComment(t, comment, "ses_role_b", map[string]any{"body": "Done."}); response.Code != http.StatusCreated {
		t.Fatalf("control: the same reply to the mention once the read answers: status=%d body=%s, want 201", response.Code, response.Body.String())
	}
}

// A pending attempt's committed session intent permits its recipient to reply to a mention
// or message, or accept a direct message as its turn, before the relay runs. Another session
// cannot answer or accept it. A reply moves the attempt out of pending, so it commits the
// attempt's receipt with its own event: no relay runs here, and the post's own intent is listed
// as pending until a receipt for its attempt says otherwise. That receipt is the attempt's one
// sent receipt, so its actor is the relay's: the attempt's requester, else the post's author
// (alice wrote both posts). A message's receipt names the replying session by the title that
// session's own actor carries, else by its stored title.
func TestASessionAnswersItsOwnPendingAttemptAfterItNamesTheSession(t *testing.T) {
	t.Parallel()
	const addressed, other = "ses_pending_a", "ses_pending_b"
	rig := newRoleRouteRepliesPending(t)

	t.Run("the mentioned session replies, and no other session does", func(t *testing.T) {
		mine := rig.pendingMention(t, "session:"+addressed, "Please re-run the broadcast spec.")
		response := rig.replyComment(t, mine, addressed, map[string]any{"body": "Re-ran: 2 passed."})
		if response.Code != http.StatusCreated {
			t.Fatalf("the mentioned session's reply to its pending attempt: status=%d body=%s, want 201",
				response.Code, response.Body.String())
		}
		reply := decodeBody[roleRouteCommentReply](t, response)
		if reply.Body != "Re-ran: 2 passed." || reply.Author.Kind != "session" || reply.Author.ID != addressed {
			t.Fatalf("the stored reply = %#v, want the mentioned session's own", reply)
		}
		if _, _, replyID := rig.commentAttempt(t, mine); replyID == nil {
			t.Fatal("the mention's attempt holds no reply after the session it names answered it")
		}
		requireReplyReceipts(t, rig.database, "comment", mine.ID, reply.ID, replyReceipt{
			state: model.DeliveryStateSent, sessionID: addressed, replyID: reply.ID, actor: "user:alice", inReplyCommit: true,
		})
		theirs := rig.pendingMention(t, "session:"+addressed, "And the second spec?")
		replyRefused(t, "another session's reply to a pending mention",
			rig.replyComment(t, theirs, other, map[string]any{"body": "Not mine to answer."}))
		if _, _, replyID := rig.commentAttempt(t, theirs); replyID != nil {
			t.Fatalf("the refused mention's attempt holds reply %s, want none", *replyID)
		}
		requireReplyReceipts(t, rig.database, "comment", theirs.ID, "")
	})

	t.Run("the targeted session replies, and no other session does", func(t *testing.T) {
		const title = "Pending reader"
		if _, err := rig.database.Pool.Exec(context.Background(), `
			insert into session_titles (session_id, title, titled_at) values ($1, $2, now())
			on conflict (session_id) do update set title = excluded.title, titled_at = excluded.titled_at
		`, addressed, title); err != nil {
			t.Fatalf("store the title of %s: %v", addressed, err)
		}
		mine := rig.pendingDirect(t, addressed, "How far is the plan?")
		response := rig.replyMessage(t, mine, addressed, map[string]any{"body": "Half-way; the seed is next."}, false)
		if response.Code != http.StatusCreated {
			t.Fatalf("the targeted session's reply to its pending attempt: status=%d body=%s, want 201",
				response.Code, response.Body.String())
		}
		reply := decodeBody[roleRouteMessageReply](t, response)
		if reply.Body != "Half-way; the seed is next." || reply.Author.Kind != "session" || reply.Author.ID != addressed {
			t.Fatalf("the stored reply = %#v, want the targeted session's own", reply)
		}
		if _, _, replyID := rig.messageAttempt(t, mine); replyID == nil {
			t.Fatal("the message's attempt holds no reply after the session it was sent to answered it")
		}
		requireReplyReceipts(t, rig.database, "message", mine.ID, reply.ID, replyReceipt{
			state: model.DeliveryStateSent, sessionID: addressed, actor: "user:alice", title: title, inReplyCommit: true,
		})
		const working = "Reading the plan"
		titled := rig.pendingDirect(t, addressed, "And the rollout?")
		answer := bearerRequest(t, rig.handler, http.MethodPost, "/api/v1/messages/"+titled.ID+"/reply", map[string]any{
			"attempt": 1, "body": "Rolling out at noon.",
			"actor": map[string]any{"kind": "session", "id": addressed, "origin": map[string]any{"session_title": working}},
		})
		if answer.Code != http.StatusCreated {
			t.Fatalf("the targeted session's titled reply to its pending attempt: status=%d body=%s, want 201",
				answer.Code, answer.Body.String())
		}
		requireReplyReceipts(t, rig.database, "message", titled.ID, decodeBody[roleRouteMessageReply](t, answer).ID, replyReceipt{
			state: model.DeliveryStateSent, sessionID: addressed, actor: "user:alice", title: working, inReplyCommit: true,
		})
		theirs := rig.pendingDirect(t, addressed, "And the seed?")
		replyRefused(t, "another session's reply to a pending direct message",
			rig.replyMessage(t, theirs, other, map[string]any{"body": "Not mine to answer."}, false))
		if _, _, replyID := rig.messageAttempt(t, theirs); replyID != nil {
			t.Fatalf("the refused message's attempt holds reply %s, want none", *replyID)
		}
		requireReplyReceipts(t, rig.database, "message", theirs.ID, "")
	})

	t.Run("the targeted session accepts, and no other session does", func(t *testing.T) {
		mine := rig.pendingDirect(t, addressed, "Take this as your turn.")
		accepted := acceptDelivery(t, rig.handler, mine.ID, 1, addressed)
		if accepted.Code != http.StatusOK {
			t.Fatalf("the targeted session's accept of its pending attempt: status=%d body=%s, want 200",
				accepted.Code, accepted.Body.String())
		}
		if attempt := decodeBody[acceptedAttempt](t, accepted); attempt.AcceptedAs == nil ||
			*attempt.AcceptedAs != "user_turn" || attempt.State != "pending" || attempt.SessionID != addressed {
			t.Fatalf("the accepted attempt = %+v, want the pending attempt accepted as the session's turn", attempt)
		}
		theirs := rig.pendingDirect(t, addressed, "Not yours to take.")
		refused := acceptDelivery(t, rig.handler, theirs.ID, 1, other)
		if refused.Code != http.StatusForbidden || responseCode(t, refused) != "ACCEPT_FORBIDDEN" {
			t.Fatalf("another session's accept of a pending attempt: status=%d body=%s, want 403 ACCEPT_FORBIDDEN",
				refused.Code, refused.Body.String())
		}
	})
}

type replyReceipt struct {
	state, sessionID, replyID, actor, title string
	inReplyCommit                           bool
}

func requireReplyReceipts(t *testing.T, database *store.Store, kind, postID, replyID string, want ...replyReceipt) {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select r.payload ->> 'state', coalesce(r.payload ->> 'session_id', ''), coalesce(r.payload ->> 'reply_id', ''),
		       concat(r.actor ->> 'kind', ':', r.actor ->> 'id'), coalesce(r.payload ->> 'title', ''),
		       coalesce(r.created_at = a.created_at, false)
		from events r
		left join events a on a.type = $4 and a.payload ->> 'id' = $5
		where r.type = $1 and r.payload ->> $2 = $3 and (r.payload ->> 'attempt')::int = 1
		order by r.id
	`, kind+".delivery", kind+"_id", postID, kind+".answered", replyID)
	if err != nil {
		t.Fatalf("read the %s receipts of %s: %v", kind, postID, err)
	}
	receipts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (replyReceipt, error) {
		var receipt replyReceipt
		err := row.Scan(&receipt.state, &receipt.sessionID, &receipt.replyID, &receipt.actor, &receipt.title, &receipt.inReplyCommit)
		return receipt, err
	})
	if err != nil {
		t.Fatalf("read the %s receipts of %s: %v", kind, postID, err)
	}
	if !slices.Equal(receipts, want) {
		t.Fatalf("the %s.delivery receipts of attempt 1 of %s = %+v, want %+v, each committed with the reply's %s.answered",
			kind, postID, receipts, want, kind)
	}
}

// A session's error callback fails its delivery and appends that attempt's receipt, which takes
// the item out of its list. A session that replaced it may still reply to the attempt, which moves
// it from failed to sent under the first session and puts the item back in that list. So the reply
// commits the attempt's sent receipt, an event that names the post: the first session's after
// read from a cursor between the two callbacks names the item once, and the read after it nothing.
// That receipt names the attempt's session, the first one, and a message's receipt names it by
// the first session's stored title, never by the title of the session that replied.
func TestASuccessorsReplyAfterAFailureIsNamedInTheFailedSessionsAfterRead(t *testing.T) {
	t.Parallel()
	f := newAnswersFixtureWith(t, nil, nil, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/sessions/"+answersSession+"/successors" {
			return false
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"session_id": answersSession, "successors": []string{answersOther}})
		return true
	})
	const failedTitle, successorTitle = "Migration runner", "Migration runner's successor"
	for session, title := range map[string]string{answersSession: failedTitle, answersOther: successorTitle} {
		if _, err := f.database.Pool.Exec(context.Background(),
			`insert into session_titles (session_id, title, titled_at) values ($1, $2, now())`, session, title,
		); err != nil {
			t.Fatalf("record %s's title: %v", session, err)
		}
	}
	for _, kind := range []string{model.SessionAnswerKindComment, model.SessionAnswerKindMessage} {
		t.Run(kind, func(t *testing.T) {
			var id, reply string
			attempt := map[string]any{"attempt": 1}
			if kind == model.SessionAnswerKindComment {
				id = f.comment(t, map[string]any{
					"body": "Run the migration, please.", "mentions": []map[string]any{{"target": "session:" + answersSession}},
				}, "alice")
				reply, attempt["target"] = "/api/v1/comments/"+id+"/reply", "session:"+answersSession
			} else {
				id = f.direct(t, answersSession, map[string]any{"body": "Run the migration, please.", "delivery": "steer"}, "alice")
				reply = "/api/v1/messages/" + id + "/reply"
			}
			refusal := maps.Clone(attempt)
			refusal["error"] = "No migration tool on this host."
			f.write(t, http.MethodPost, reply, refusal, answersSession)
			f.publishOutbox(t)
			f.catchUpAnswers(t)
			failed := f.list(t, answersSession, "")
			if slices.ContainsFunc(failed.Items, func(item displaymodel.SessionAnswerWithTrees) bool { return item.ID == id }) {
				t.Fatalf("%s's list after its error callback holds %s %s, want it gone with its failed attempt", answersSession, kind, id)
			}

			answer := maps.Clone(attempt)
			answer["body"] = "Ran it: 2 passed."
			answered := f.write(t, http.MethodPost, reply, answer, answersOther)
			relayed := replyReceipt{state: model.DeliveryStateSent, sessionID: answersSession, actor: "user:alice"}
			sent := replyReceipt{
				state: model.DeliveryStateSent, sessionID: answersSession, actor: "user:alice", inReplyCommit: true,
			}
			if kind == model.SessionAnswerKindComment {
				sent.replyID = answered
			} else {
				relayed.title, sent.title = "Answers", failedTitle
			}
			requireReplyReceipts(t, f.database, kind, id, answered, relayed,
				replyReceipt{state: model.DeliveryStateFailed, sessionID: answersSession, actor: "session:" + answersSession},
				sent,
			)
			f.publishOutbox(t)
			f.catchUpAnswers(t)
			changes := f.changesAfter(t, answersSession, failed.Cursor)
			if len(changes.Changed) != 1 || changes.Changed[0].Kind != kind || changes.Changed[0].ID != id || len(changes.Removed) != 0 {
				t.Fatalf("%s's after read past its error callback names %+v changed and %+v removed, want only %s %s",
					answersSession, changes.Changed, changes.Removed, kind, id)
			}
			if quiet := f.changesAfter(t, answersSession, changes.Cursor); len(quiet.Changed) != 0 || len(quiet.Removed) != 0 {
				t.Fatalf("%s's next after read names %+v changed and %+v removed, want nothing", answersSession, quiet.Changed, quiet.Removed)
			}
		})
	}
}

// Two sessions answer each other's mention at once. Each reply commits the receipt of the attempt
// it answers, and that receipt's actor is the attempt's requester, the other session. A receipt
// stamps no session title, so each reply's transaction records the title of its own replier alone
// (the deferred events_session_title trigger): replies that each recorded both titles, in opposite
// orders, would deadlock at commit. The overlap is forced: a third transaction holds the first
// replier's title row, so the first reply's commit waits on it, the second reply commits or waits
// beside it, and then the row is let go. Both replies commit, and no receipt carries a title.
func TestTwoSessionsAnsweringEachOthersMentionsAtOnceBothCommit(t *testing.T) {
	t.Parallel()
	const first, second = "ses_reciprocal_a", "ses_reciprocal_b"
	ctx := context.Background()
	rig := newRoleRouteRepliesPending(t)
	other := createInteractionIssue(t, rig.handler, "RECIP", "The second session's mention", "before")
	titled := func(session string) map[string]any {
		return map[string]any{"kind": "session", "id": session, "origin": map[string]any{"session_title": "Title of " + session}}
	}
	mention := func(issue, author, target string) string {
		response := sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
			"body": "Over to you.", "delivery": "steer", "actor": titled(author),
			"mentions": []map[string]any{{"target": "session:" + target}},
		})
		if response.Code != http.StatusCreated {
			t.Fatalf("%s's mention of %s: status=%d body=%s", author, target, response.Code, response.Body.String())
		}
		return decodeBody[struct {
			ID string `json:"id"`
		}](t, response).ID
	}
	toFirst, toSecond := mention(rig.issue, second, first), mention(other.Key, first, second)
	reply := func(commentID, session string) <-chan *httptest.ResponseRecorder {
		data, err := json.Marshal(map[string]any{"attempt": 1, "body": "On it.", "actor": titled(session)})
		if err != nil {
			t.Fatalf("encode %s's reply: %v", session, err)
		}
		request := httptest.NewRequest(http.MethodPost, "/api/v1/comments/"+commentID+"/reply", strings.NewReader(string(data)))
		request.Header.Set("Authorization", "Bearer agent-token")
		request.Header.Set("Content-Type", "application/json")
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			recorder := httptest.NewRecorder()
			rig.handler.ServeHTTP(recorder, request)
			answered <- recorder
		}()
		return answered
	}
	waiting := func() int {
		var waiters int
		if err := rig.database.Pool.QueryRow(ctx, `
			select count(*) from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock'
		`).Scan(&waiters); err != nil {
			t.Fatalf("count the transactions waiting on a lock: %v", err)
		}
		return waiters
	}

	holder, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds %s's title row: %v", first, err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	var held string
	if err := holder.QueryRow(ctx, `select session_id from session_titles where session_id = $1 for update`, first).Scan(&held); err != nil {
		t.Fatalf("hold %s's title row: %v", first, err)
	}
	firstReply := reply(toFirst, first)
	testwait.Until(t, "the first reply's commit to wait on its replier's title row", func() (int, bool) {
		waiters := waiting()
		return waiters, waiters >= 1
	})
	secondReply := reply(toSecond, second)
	var secondAnswer *httptest.ResponseRecorder
	testwait.Until(t, "the second reply to commit, or to wait beside the first", func() (int, bool) {
		select {
		case secondAnswer = <-secondReply:
			return 0, true
		default:
		}
		waiters := waiting()
		return waiters, waiters >= 2
	})
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("let go of %s's title row: %v", first, err)
	}
	firstAnswer := testwait.Receive(t, "the first reply", firstReply)
	if secondAnswer == nil {
		secondAnswer = testwait.Receive(t, "the second reply", secondReply)
	}
	for session, answer := range map[string]*httptest.ResponseRecorder{first: firstAnswer, second: secondAnswer} {
		if answer.Code != http.StatusCreated {
			t.Errorf("%s's reply beside the other's: status=%d body=%s, want 201", session, answer.Code, answer.Body.String())
		}
	}
	var titledReceipts int
	if err := rig.database.Pool.QueryRow(ctx, `
		select count(*) from events
		where type = 'comment.delivery' and payload ->> 'comment_id' = any($1)
		  and coalesce(actor -> 'origin' ->> 'session_title', '') <> ''
	`, []string{toFirst, toSecond}).Scan(&titledReceipts); err != nil {
		t.Fatalf("read the replies' receipts: %v", err)
	}
	if titledReceipts != 0 {
		t.Fatalf("%d of the replies' receipts carry a session title, want none", titledReceipts)
	}
}
