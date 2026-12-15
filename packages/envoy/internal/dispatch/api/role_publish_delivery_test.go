package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A role no live session holds gets no delivery from Dispatch, whatever the listener's read of the
// role says on its no-holder 404: a person's message and mention of such a role fail with the
// listener's own no-holder answer, naming no session, and nothing is published for the role. The
// release before this one does the same, and it cannot settle a delivery kept for the role's first
// holder: its outbox passes the listener's notice of the kept copy's end over (its source event id
// is no number) and moves the cursor both releases share past it, so such an attempt would read
// queued for good once that release reads the notices. An attempt a release that kept deliveries
// for a role already recorded queued, naming no session, is still answered by the role's live
// holder (keptRoleReplier), and still settled by the outbox when the listener's notice of its
// copy's end arrives (internal/dispatch/outbox, settleKeptDelivery).

// messageReceipt is the state, session and title of attempt 1's message.delivery receipt of the
// message messageID.
func messageReceipt(t *testing.T, database *store.Store, messageID string) (state, session, title string) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), `
		select payload ->> 'state', coalesce(payload ->> 'session_id', ''), coalesce(payload ->> 'title', '')
		from events
		where type = 'message.delivery' and payload ->> 'message_id' = $1 and (payload ->> 'attempt')::int = 1
	`, messageID).Scan(&state, &session, &title); err != nil {
		t.Fatalf("read attempt 1's receipt of message %s: %v", messageID, err)
	}
	return state, session, title
}

// A person's message and mention of a role no live session holds fail with the listener's
// no-holder answer, naming no session and no envelope, and nothing is published or sent, whether
// the role read says the role token's project answers (answering true, for a role whose agents
// have stopped and for one none of whose agents has run), leaves that out, or writes it false. The
// control is the same role once the listener names a live holder: the message and the mention are
// each sent to that holder, so the listener's records of what reached it are read for what they
// hold.
func TestARoleMessageAndMentionOfARoleNoLiveSessionHoldsFailWhateverTheRoleReadSays(t *testing.T) {
	t.Parallel()
	const holder = "live-reviewer"
	for _, tc := range []struct {
		name                      string
		role                      string
		notAnswering, writesFalse bool
		// liveHolder names a live holder in the role read: the control.
		liveHolder bool
	}{
		{name: "its project answering, its agents stopped", role: handedOffRole},
		{name: "its project answering, no agent of it run", role: unstartedRole},
		{name: "its project's answering left out", role: handedOffRole, notAnswering: true},
		{name: "its project's answering written false", role: unstartedRole, notAnswering: true, writesFalse: true},
		{name: "control: a live holder", role: unstartedRole, liveHolder: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			listener := newStoppedAgentListener(t)
			listener.notAnswering.Store(tc.notAnswering)
			listener.writesFalse.Store(tc.writesFalse)
			wantState, wantSession, wantFailure := model.DeliveryStateFailed, "", "no holder for role "+tc.role
			if tc.liveHolder {
				listener.roleHolder.Store(new(holder))
				wantState, wantSession, wantFailure = model.DeliveryStateSent, holder, ""
			}
			handler, database := newTargetedMessageHandler(t, listener.URL)
			issue := createInteractionIssue(t, handler, "TEST", "Unheld role", "before")
			roleTarget := "role:" + tc.role

			message := createIssueMessage(t, handler, issue.Key, map[string]any{
				"body": "Who holds this?", "target": roleTarget, "delivery": "aside",
			}, "alice")
			if got := message.Deliveries; len(got) != 1 || got[0].State != wantState || got[0].SessionID != wantSession ||
				deref(got[0].Error) != wantFailure || (got[0].EnvelopeID != nil) != tc.liveHolder {
				t.Fatalf("the role message's deliveries = %#v, want one %s attempt to %q failing %q, with an envelope %t",
					got, wantState, wantSession, wantFailure, tc.liveHolder)
			}
			if state, session, _ := messageReceipt(t, database, message.ID); state != wantState || session != wantSession {
				t.Fatalf("the role message's receipt names %s to %q, want %s to %q", state, session, wantState, wantSession)
			}

			comment := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
				"body": "Can the role explain this?", "delivery": "btw",
				"mentions": []map[string]any{{"target": roleTarget}},
			}))
			settled := settledCommentDeliveries(t, database, comment.ID)
			if len(settled) != 1 || settled[0].State != wantState || deref(settled[0].SessionID) != wantSession ||
				deref(settled[0].Error) != wantFailure || (settled[0].EnvelopeID != nil) != tc.liveHolder {
				t.Fatalf("the role mention's attempts = %#v (row %q), want one %s attempt to %q failing %q, with an envelope %t",
					settled, commentAttemptRow(t, database, comment.ID, roleTarget, 1), wantState, wantSession, wantFailure, tc.liveHolder)
			}
			if row, want := commentAttemptRow(t, database, comment.ID, roleTarget, 1),
				wantState+"/"+wantFailure+"//"+wantSession; row != want {
				t.Fatalf("the role mention's attempt row = %q, want %q", row, want)
			}

			if published := listener.published(); len(published) != 0 {
				t.Fatalf("listener publishes = %#v, want none", published)
			}
			wantSent := []string{}
			if tc.liveHolder {
				wantSent = []string{holder, holder}
			}
			if sent := listener.sent(); !slices.Equal(sent, wantSent) {
				t.Fatalf("listener sends = %q, want %q", sent, wantSent)
			}
		})
	}
}

// keptForRoleEarlier posts a person's message and mention of the role roleTarget names on the
// issue key, while no live session holds the role, and leaves attempt 1 of each as a release that
// kept deliveries for a role's first holder recorded it: queued, naming no session and no failure,
// with the envelope of the copy the listener kept. This release records no such attempt (each
// fails with the listener's no-holder answer), but a database a release that kept them served can
// hold one, and it is answered and settled all the same.
func keptForRoleEarlier(
	t *testing.T, handler http.Handler, database *store.Store, key, roleTarget string,
) (model.Message, mentionedCommentRead) {
	t.Helper()
	message := createIssueMessage(t, handler, key, map[string]any{
		"body": "Who holds this?", "target": roleTarget, "delivery": "aside",
	}, "alice")
	comment := decodeMentionedComment(t, postMentionedComment(t, handler, key, map[string]any{
		"body": "Can the reviewer explain this?", "delivery": "btw",
		"mentions": []map[string]any{{"target": roleTarget}},
	}))
	settledCommentDeliveries(t, database, comment.ID)
	for _, kept := range []struct{ what, statement, id string }{
		{"the message's", `update message_deliveries set state = 'queued', error = null, session_id = '',
			envelope_id = 'kept-message' where message_id = $1 and attempt = 1`, message.ID},
		{"the mention's", `update comment_deliveries set state = 'queued', error = null, session_id = null,
			envelope_id = 'kept-mention' where comment_id = $1 and attempt = 1`, comment.ID},
	} {
		if tag, err := database.Pool.Exec(t.Context(), kept.statement, kept.id); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("record %s attempt kept for the role: %v (%d rows)", kept.what, err, tag.RowsAffected())
		}
	}
	return message, comment
}

// A message and a mention a release that kept deliveries for a role recorded kept (the listener's
// 202) name no session, and the listener hands them to whichever session holds the role live
// first. That session's reply is taken: the session the listener names as the role's holder when
// the reply comes may answer, and its reply pins the attempt to it, so the attempt reads answered,
// the message's thread carries the reply the card shows, and every later reply is judged by the
// check every reply passes. A session that does not hold the role is refused, and a listener that
// does not answer is a 503 the holder retries. Once the holder has answered, a later live holder
// of the role may still answer the attempt, as the live holder may answer any attempt sent for its
// role (roleHolderReply): it is answered with the stored answer, and nothing it sends is stored or
// moves the attempt off the holder.
func TestTheFirstHolderOfARoleMayReplyToWhatWasKeptForIt(t *testing.T) {
	t.Parallel()
	const holder, intruder, successor = "first-reviewer", "intruder", "successor-reviewer"
	listener := newStoppedAgentListener(t)
	handler, database := newTargetedMessageHandler(t, listener.URL)
	issue := createInteractionIssue(t, handler, "TEST", "Unheld role reply", "before")
	roleTarget := "role:" + unstartedRole

	message, comment := keptForRoleEarlier(t, handler, database, issue.Key, roleTarget)
	replyToMention := func(sessionID string) *httptest.ResponseRecorder {
		return bearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/reply", map[string]any{
			"actor": map[string]any{"kind": "session", "id": sessionID}, "attempt": 1, "target": roleTarget,
			"body": "Answered by " + sessionID + ".",
		})
	}
	messageSession := func() string {
		var session string
		if err := database.Pool.QueryRow(t.Context(),
			`select coalesce(session_id, '') from message_deliveries where message_id = $1 and attempt = 1`, message.ID,
		).Scan(&session); err != nil {
			t.Fatalf("read the message's attempt: %v", err)
		}
		return session
	}
	forbidden := func(name string, response *httptest.ResponseRecorder) {
		t.Helper()
		if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), `"code":"REPLY_FORBIDDEN"`) {
			t.Fatalf("%s: status=%d body=%s, want 403 REPLY_FORBIDDEN", name, response.Code, response.Body.String())
		}
	}
	listener.roleHolder.Store(new(holder))

	// A session that does not hold the role is refused, and nothing is pinned.
	forbidden("the intruder's reply to the message", replyAs(t, handler, message.ID, intruder, "Not mine."))
	forbidden("the intruder's reply to the mention", replyToMention(intruder))
	if session := messageSession(); session != "" {
		t.Fatalf("the message's attempt names %q after a refused reply, want no session", session)
	}

	// A listener that does not answer cannot say who holds the role: the holder is told to try
	// again, not refused.
	listener.rolesDown.Store(true)
	for name, response := range map[string]*httptest.ResponseRecorder{
		"the message": replyAs(t, handler, message.ID, holder, "Retry me."),
		"the mention": replyToMention(holder),
	} {
		if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), `"code":"ENVOY_UNAVAILABLE"`) {
			t.Fatalf("the holder's reply to %s while the listener is down: status=%d body=%s, want 503 ENVOY_UNAVAILABLE",
				name, response.Code, response.Body.String())
		}
	}
	listener.rolesDown.Store(false)

	// The role's holder answers both, and each attempt is pinned to it and reads answered.
	assertAnswered(t, "the holder's reply to the message", replyAs(t, handler, message.ID, holder, "I hold it now."), message.ID)
	if answered := replyToMention(holder); answered.Code != http.StatusCreated {
		t.Fatalf("the holder's reply to the mention: status=%d body=%s, want 201", answered.Code, answered.Body.String())
	}
	if session := messageSession(); session != holder {
		t.Fatalf("the message's attempt names %q after the holder's reply, want %s", session, holder)
	}
	if row := commentAttemptRow(t, database, comment.ID, roleTarget, 1); !strings.HasPrefix(row, "sent//") ||
		!strings.HasSuffix(row, "/"+holder) || row == "sent///"+holder {
		t.Fatalf("the mention's attempt row = %q, want it sent, answered and pinned to %s", row, holder)
	}
	// The message's card is drawn from the issue's message list: its thread carries the holder's
	// reply to it, which the card reads as the message's answer.
	var answer *shapedMessage
	for _, row := range issueMessageRows(t, handler, issue.Key) {
		if row.Message.ID != message.ID {
			continue
		}
		if got := row.Message.Deliveries; len(got) != 1 || got[0].SessionID != holder || got[0].ReplyID == nil {
			t.Fatalf("the listed message's deliveries = %#v, want its attempt answered by %s", got, holder)
		}
		for i := range row.Replies {
			if reply := &row.Replies[i]; reply.InReplyTo != nil && *reply.InReplyTo == message.ID && reply.Author.ID == holder {
				answer = reply
			}
		}
	}
	if answer == nil || answer.Body != "I hold it now." {
		t.Fatalf("the listed message's thread carries %#v, want the holder's reply", answer)
	}

	// Pinned and answered, the attempt keeps its holder's answer. A later live holder of the role
	// passes the reply check as the role-holder rule lets it, and is answered with that stored
	// answer, 200: its own reply is stored nowhere, and the attempt still names the holder.
	listener.roleHolder.Store(new(successor))
	for name, response := range map[string]*httptest.ResponseRecorder{
		"the message": replyAs(t, handler, message.ID, successor, "Me too."),
		"the mention": replyToMention(successor),
	} {
		body := response.Body.String()
		if response.Code != http.StatusOK || !strings.Contains(body, `"id":"`+holder+`"`) ||
			strings.Contains(body, "Me too.") || strings.Contains(body, "Answered by "+successor) {
			t.Fatalf("the successor's reply to %s: status=%d body=%s, want 200 with the holder's stored answer", name, response.Code, body)
		}
	}
	if session := messageSession(); session != holder {
		t.Fatalf("the message's attempt names %q after the successor's reply, want %s", session, holder)
	}
	if row := commentAttemptRow(t, database, comment.ID, roleTarget, 1); !strings.HasSuffix(row, "/"+holder) {
		t.Fatalf("the mention's attempt row = %q after the successor's reply, want it still pinned to %s", row, holder)
	}
	for _, row := range issueMessageRows(t, handler, issue.Key) {
		for i := range row.Replies {
			if row.Replies[i].Author.ID == successor {
				t.Fatalf("the issue's messages carry a reply by %s: %#v, want none stored", successor, row.Replies[i])
			}
		}
	}
}

// The listener hands what it kept for a role to a live holder alone, so a session it calls the
// role's holder while that holder is only unresponsive did not get a message kept for the role by
// a release that kept such deliveries, and may not answer it: its reply to the message and to the
// mention is refused 403 REPLY_FORBIDDEN, as the role-holder rule refuses a holder that is not
// live (lookUpRoleHolderReply), and pins neither attempt, each still queued with no session. The
// control is the same session once the listener calls it live: its replies are taken, and pin
// each attempt to it.
func TestAnUnresponsiveHolderOfARoleMayNotReplyToWhatWasKeptForIt(t *testing.T) {
	t.Parallel()
	const holder = "stalled-reviewer"
	listener := newStoppedAgentListener(t)
	handler, database := newTargetedMessageHandler(t, listener.URL)
	issue := createInteractionIssue(t, handler, "TEST", "Unresponsive holder reply", "before")
	roleTarget := "role:" + unstartedRole

	message, comment := keptForRoleEarlier(t, handler, database, issue.Key, roleTarget)
	replyToMention := func(body string) *httptest.ResponseRecorder {
		return bearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/reply", map[string]any{
			"actor": map[string]any{"kind": "session", "id": holder}, "attempt": 1, "target": roleTarget, "body": body,
		})
	}
	messageSession := func() string {
		var session string
		if err := database.Pool.QueryRow(t.Context(),
			`select coalesce(session_id, '') from message_deliveries where message_id = $1 and attempt = 1`, message.ID,
		).Scan(&session); err != nil {
			t.Fatalf("read the message's attempt: %v", err)
		}
		return session
	}
	listener.roleHolder.Store(new(holder))
	listener.holderUnresponsive.Store(true)

	for name, response := range map[string]*httptest.ResponseRecorder{
		"the message": replyAs(t, handler, message.ID, holder, "Stalled, but here."),
		"the mention": replyToMention("Stalled, but here."),
	} {
		if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), `"code":"REPLY_FORBIDDEN"`) {
			t.Fatalf("the unresponsive holder's reply to %s: status=%d body=%s, want 403 REPLY_FORBIDDEN",
				name, response.Code, response.Body.String())
		}
	}
	if session := messageSession(); session != "" {
		t.Fatalf("the message's attempt names %q after the unresponsive holder's reply, want no session", session)
	}
	if row := commentAttemptRow(t, database, comment.ID, roleTarget, 1); row != model.DeliveryStateQueued+"///" {
		t.Fatalf("the mention's attempt row = %q after the unresponsive holder's reply, want queued with no session", row)
	}

	listener.holderUnresponsive.Store(false)
	assertAnswered(t, "the live holder's reply to the message", replyAs(t, handler, message.ID, holder, "Live now."), message.ID)
	if answered := replyToMention("Live now."); answered.Code != http.StatusCreated {
		t.Fatalf("the live holder's reply to the mention: status=%d body=%s, want 201", answered.Code, answered.Body.String())
	}
	if session := messageSession(); session != holder {
		t.Fatalf("the message's attempt names %q after the live holder's reply, want %s", session, holder)
	}
	if row := commentAttemptRow(t, database, comment.ID, roleTarget, 1); !strings.HasSuffix(row, "/"+holder) {
		t.Fatalf("the mention's attempt row = %q after the live holder's reply, want it pinned to %s", row, holder)
	}
}
