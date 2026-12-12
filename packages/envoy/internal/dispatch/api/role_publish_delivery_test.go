package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A role no live session holds is still answered while its project's Legion daemon answers: the
// listener hands a publish for the role to the daemon of the role's newest stopped agent, keeps it
// for the role's first holder where it hands it to no stopped agent, and raises the role's wake, or
// delivers it to a live holder that took the role meanwhile (cmd/listener/legion_handoff.go,
// confirmed.go), and its read of the role says so on its no-holder 404
// (listenerwire.RoleRefusal.Answering). So Dispatch publishes a person's message and mention of
// such a role on the role's topic, with keep and the post it delivers (publishForRole), and records
// on the attempt what the listener's answer names: the session it reached, sent, or queued for the
// role's holder with no session. Dispatch chooses no stopped session itself.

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

// A message and a mention of a role whose read answers answering true, which the listener hands to
// the daemon of the role's newest stopped agent (its 200 naming that agent as recipient), are each
// recorded sent to that agent, the message's receipt naming it by the title Dispatch's own read
// gives it (delivery.ResolveSessionTitles). Each was published on the role's topic, kept and naming
// its post, and nothing was sent to a session: the listener chose the agent. That agent's reply,
// which its daemon posts, answers each, and the role's older agent, which the attempts do not name,
// is refused.
func TestARoleMessageAndMentionTheListenerHandsToTheRolesStoppedAgentRecordThatAgentAndTakeItsReply(t *testing.T) {
	t.Parallel()
	const title = "planner of TEST-1"
	listener := newStoppedAgentListener(t)
	handler, database := newTargetedMessageHandler(t, listener.URL)
	issue := createInteractionIssue(t, handler, "TEST", "Handed-off role", "before")
	roleTarget := "role:" + handedOffRole
	// The title the agent stamped on what it wrote, which Dispatch keeps a row of per session.
	if _, err := database.Pool.Exec(t.Context(),
		`insert into session_titles (session_id, title, titled_at) values ($1, $2, now())`, stoppedNewest, title,
	); err != nil {
		t.Fatalf("record %s's title: %v", stoppedNewest, err)
	}

	message := createIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "Who planned this?", "target": roleTarget, "delivery": "aside",
	}, "alice")
	assertHandedOff(t, "the role message", message, stoppedNewest)
	if state, session, named := messageReceipt(t, database, message.ID); state != model.DeliveryStateSent || session != stoppedNewest || named != title {
		t.Fatalf("the role message's receipt names %s to %q titled %q, want sent to %s titled %q", state, session, named, stoppedNewest, title)
	}

	comment := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Can the planner explain this?", "delivery": "btw", "mentions": []map[string]any{{"target": roleTarget}},
	}))
	settled := settledCommentDeliveries(t, database, comment.ID)
	if len(settled) != 1 || settled[0].State != model.DeliveryStateSent || deref(settled[0].SessionID) != stoppedNewest || settled[0].Error != nil {
		t.Fatalf("the role mention = %#v, want attempt 1 sent to %s", settled, stoppedNewest)
	}
	if row := commentAttemptRow(t, database, comment.ID, roleTarget, 1); row != "sent///"+stoppedNewest {
		t.Fatalf("the role mention's attempt row = %q, want sent to %s", row, stoppedNewest)
	}

	published := listener.published()
	if len(published) != 2 {
		t.Fatalf("listener publishes = %#v, want the message's and the mention's", published)
	}
	for i, want := range []struct{ kind, id string }{{kind: "message", id: message.ID}, {kind: "comment", id: comment.ID}} {
		got := published[i]
		post, _ := got["dispatch_post"].(map[string]any)
		if got["topic"] != contracts.RoleTopicPrefix+handedOffRole || got["keep"] != true || post["kind"] != want.kind || post["id"] != want.id {
			t.Fatalf("publish %d = %#v, want it on the role's topic, kept, naming the %s %s", i, got, want.kind, want.id)
		}
	}
	if sent := listener.sent(); len(sent) != 0 {
		t.Fatalf("listener sends = %v, want none: the listener chooses the role's agent", sent)
	}
	requireHandedOffTo(t, listener, stoppedNewest, 2)

	older := replyAs(t, handler, message.ID, stoppedAgent, "Not me.")
	if older.Code != http.StatusForbidden || !strings.Contains(older.Body.String(), `"code":"REPLY_FORBIDDEN"`) {
		t.Fatalf("the older agent's reply: status=%d body=%s, want 403 REPLY_FORBIDDEN", older.Code, older.Body.String())
	}
	assertAnswered(t, "the role message", replyAs(t, handler, message.ID, stoppedNewest, "I did."), message.ID)
	answered := bearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": stoppedNewest}, "attempt": 1, "target": roleTarget,
		"body": "Answered by " + stoppedNewest + "'s daemon.",
	})
	if answered.Code != http.StatusCreated {
		t.Fatalf("%s's reply to the role mention: status=%d body=%s, want 201", stoppedNewest, answered.Code, answered.Body.String())
	}
}

// A person's message and mention of a role whose read answers answering true are each published on
// the role's topic, kept, from Dispatch, under its own key, naming no session and the post it
// delivers, and each attempt records what the listener's answer says: its 202, kept for the role's
// first holder, queued with the kept copy's envelope and no session; its 200 naming the role's
// stopped agent as recipient, or a live holder that claimed the role meanwhile, sent to that
// session, the message's receipt naming no title where Dispatch's own read has none; its 404,
// failed with the listener's no-holder answer. A role whose read leaves answering out keeps that
// answer, and nothing is published, but for one case INFRA-6726's architect's decision excepts
// (dispatch://INFRA-8837/comment/14ccdacd-de90-4e0c-9b15-fc3b9bf3298f): a comment's mention of a
// Legion role of the comment's own issue and project is kept for the role's first holder
// (keptForIssueRole) and published once, while the message to that role still keeps the answer.
func TestARoleMessageAndMentionWhoseRoleReadSaysItsProjectAnswersArePublishedForTheRole(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		role         string
		notAnswering bool
		// publishAnswer is the status the listener answers a role publish with, where it names one
		// (stoppedAgentListener.publishAnswer).
		publishAnswer int32
		// The outcome both the message's attempt and the mention's record: the state, the session
		// ("" for none), the failure ("" for none), and the prefix of the envelope ("" for none).
		wantState, wantSession, wantFailure, wantEnvelope string
		// published says the message and the mention were each published on the role's topic.
		published bool
		// mentionKept says the mention, unlike the message, was published on the role's topic and
		// kept for its first holder, queued with the kept copy's envelope and no session: the
		// decision's case, a mention of a role of the comment's own issue whose project does not
		// answer.
		mentionKept bool
	}{
		{
			name: "the listener kept it for the role (its 202)", role: unstartedRole,
			wantState: model.DeliveryStateQueued, wantEnvelope: "kept-", published: true,
		},
		{
			name: "the listener handed it to the role's stopped agent", role: handedOffRole,
			wantState: model.DeliveryStateSent, wantSession: stoppedNewest, wantEnvelope: "handed-off-", published: true,
		},
		{
			name: "a live session claimed the role by the publish", role: unstartedRole, publishAnswer: http.StatusOK,
			wantState: model.DeliveryStateSent, wantSession: "woken", wantEnvelope: "delivered-", published: true,
		},
		{
			name: "the listener kept nothing", role: unstartedRole, publishAnswer: http.StatusNotFound,
			wantState: model.DeliveryStateFailed, wantFailure: "no holder for role " + unstartedRole, published: true,
		},
		{
			name: "control: its project not answering, a role of another issue", role: "legion-test-test-2-planner", notAnswering: true,
			wantState: model.DeliveryStateFailed, wantFailure: "no holder for role legion-test-test-2-planner",
		},
		{
			name: "its project not answering, a role of the comment's own issue", role: handedOffRole, notAnswering: true,
			wantState: model.DeliveryStateFailed, wantFailure: "no holder for role " + handedOffRole, mentionKept: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			listener := newStoppedAgentListener(t)
			listener.notAnswering.Store(tc.notAnswering)
			listener.publishAnswer.Store(tc.publishAnswer)
			handler, database := newTargetedMessageHandler(t, listener.URL)
			issue := createInteractionIssue(t, handler, "TEST", "Unheld role", "before")
			roleTarget := "role:" + tc.role
			envelopeLike := func(envelope *string, prefix string) bool {
				if prefix == "" {
					return envelope == nil
				}
				return envelope != nil && strings.HasPrefix(*envelope, prefix)
			}
			// The mention records what the message records, but in the decision's case, where it
			// is kept for the role's first holder.
			mentionState, mentionFailure, mentionEnvelope := tc.wantState, tc.wantFailure, tc.wantEnvelope
			if tc.mentionKept {
				mentionState, mentionFailure, mentionEnvelope = model.DeliveryStateQueued, "", "kept-"
			}

			message := createIssueMessage(t, handler, issue.Key, map[string]any{
				"body": "Who holds this?", "target": roleTarget, "delivery": "aside",
			}, "alice")
			if got := message.Deliveries; len(got) != 1 || got[0].State != tc.wantState || got[0].SessionID != tc.wantSession ||
				deref(got[0].Error) != tc.wantFailure || !envelopeLike(got[0].EnvelopeID, tc.wantEnvelope) {
				t.Fatalf("the role message's deliveries = %#v, want one %s attempt to %q failing %q with an envelope %q",
					got, tc.wantState, tc.wantSession, tc.wantFailure, tc.wantEnvelope)
			}
			if state, session, title := messageReceipt(t, database, message.ID); state != tc.wantState || session != tc.wantSession || title != "" {
				t.Fatalf("the role message's receipt names %s to %q titled %q, want %s to %q with no title", state, session, title, tc.wantState, tc.wantSession)
			}

			comment := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
				"body": "Can the role explain this?", "delivery": "btw",
				"mentions": []map[string]any{{"target": roleTarget}},
			}))
			settled := settledCommentDeliveries(t, database, comment.ID)
			if len(settled) != 1 || settled[0].State != mentionState || deref(settled[0].SessionID) != tc.wantSession ||
				deref(settled[0].Error) != mentionFailure || !envelopeLike(settled[0].EnvelopeID, mentionEnvelope) {
				t.Fatalf("the role mention's attempts = %#v, want one %s attempt to %q failing %q with an envelope %q",
					settled, mentionState, tc.wantSession, mentionFailure, mentionEnvelope)
			}
			if row, want := commentAttemptRow(t, database, comment.ID, roleTarget, 1),
				mentionState+"/"+mentionFailure+"//"+tc.wantSession; row != want {
				t.Fatalf("the role mention's attempt row = %q, want %q", row, want)
			}

			type wantPublish struct{ key, expectsReply, mode, postKind, postID string }
			var wants []wantPublish
			if tc.published {
				wants = append(wants, wantPublish{key: message.ID + ":aside", expectsReply: "optional", mode: "aside", postKind: "message", postID: message.ID})
			}
			if tc.published || tc.mentionKept {
				wants = append(wants, wantPublish{key: model.CommentMentionIdempotencyKey(comment.ID, roleTarget, "btw"), expectsReply: "required", mode: "btw", postKind: "comment", postID: comment.ID})
			}
			published := listener.published()
			if len(published) != len(wants) {
				t.Fatalf("listener publishes = %#v, want %d: %+v", published, len(wants), wants)
			}
			for i, want := range wants {
				got := published[i]
				if got["topic"] != contracts.RoleTopicPrefix+tc.role || got["keep"] != true || got["source"] != "dispatch" ||
					got["idempotency_key"] != want.key || got["expects_reply"] != want.expectsReply {
					t.Fatalf("publish %d = %#v, want it on the role's topic, kept, from dispatch, under %q expecting %q",
						i, got, want.key, want.expectsReply)
				}
				if _, named := got["target_session"]; named {
					t.Fatalf("publish %d = %#v, want it to name no session", i, got)
				}
				// The post the publish delivers, which the listener keeps the copy for and names
				// back to Dispatch when the copy's hour ends.
				if post, _ := got["dispatch_post"].(map[string]any); post["kind"] != want.postKind || post["id"] != want.postID {
					t.Fatalf("publish %d names the post %#v, want the %s %s it delivers", i, got["dispatch_post"], want.postKind, want.postID)
				}
				var frame struct {
					Delivery struct {
						Attempt int    `json:"attempt"`
						Mode    string `json:"mode"`
					} `json:"delivery"`
				}
				payload, _ := got["payload"].(string)
				if err := json.Unmarshal([]byte(payload), &frame); err != nil || frame.Delivery.Attempt != 1 ||
					frame.Delivery.Mode != want.mode {
					t.Fatalf("publish %d's payload = %q (%v), want the delivery frame of attempt 1 in %s", i, payload, err, want.mode)
				}
			}
			if sent := listener.sent(); len(sent) != 0 {
				t.Fatalf("listener sends = %v, want none", sent)
			}
		})
	}
}

// A message and a mention the listener kept for a role (its 202) name no session, and the listener
// hands them to whichever session holds the role live first. That session's reply is taken: the
// session the listener names as the role's holder when the reply comes may answer, and its reply
// pins the attempt to it, so the attempt reads answered, the message's thread carries the reply the
// card shows, and every later reply is judged by the check every reply passes. A session that does
// not hold the role is refused, and a listener that does not answer is a 503 the holder retries.
// Once the holder has answered, a later live holder of the role may still answer the attempt, as
// the live holder may answer any attempt sent for its role (roleHolderReply): it is answered with
// the stored answer, and nothing it sends is stored or moves the attempt off the holder.
func TestTheFirstHolderOfARoleMayReplyToWhatWasKeptForIt(t *testing.T) {
	t.Parallel()
	const holder, intruder, successor = "first-reviewer", "intruder", "successor-reviewer"
	listener := newStoppedAgentListener(t)
	handler, database := newTargetedMessageHandler(t, listener.URL)
	issue := createInteractionIssue(t, handler, "TEST", "Unheld role reply", "before")
	roleTarget := "role:" + unstartedRole

	message := createIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "Who holds this?", "target": roleTarget, "delivery": "aside",
	}, "alice")
	if got := message.Deliveries; len(got) != 1 || got[0].State != model.DeliveryStateQueued || got[0].SessionID != "" {
		t.Fatalf("the role message's deliveries = %#v, want one queued attempt naming no session", got)
	}
	comment := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Can the reviewer explain this?", "delivery": "btw",
		"mentions": []map[string]any{{"target": roleTarget}},
	}))
	if settled := settledCommentDeliveries(t, database, comment.ID); len(settled) != 1 ||
		settled[0].State != model.DeliveryStateQueued || settled[0].SessionID != nil {
		t.Fatalf("the role mention's attempts = %#v, want one queued attempt naming no session", settled)
	}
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
// role's holder while that holder is only unresponsive did not get a message Dispatch kept for the
// role, and may not answer it: its reply to the message and to the mention is refused 403
// REPLY_FORBIDDEN, as the role-holder rule refuses a holder that is not live
// (lookUpRoleHolderReply), and pins neither attempt, each still queued with no session. The
// control is the same session once the listener calls it live: its replies are taken, and pin
// each attempt to it.
func TestAnUnresponsiveHolderOfARoleMayNotReplyToWhatWasKeptForIt(t *testing.T) {
	t.Parallel()
	const holder = "stalled-reviewer"
	listener := newStoppedAgentListener(t)
	handler, database := newTargetedMessageHandler(t, listener.URL)
	issue := createInteractionIssue(t, handler, "TEST", "Unresponsive holder reply", "before")
	roleTarget := "role:" + unstartedRole

	message := createIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "Who holds this?", "target": roleTarget, "delivery": "aside",
	}, "alice")
	if got := message.Deliveries; len(got) != 1 || got[0].State != model.DeliveryStateQueued || got[0].SessionID != "" {
		t.Fatalf("the role message's deliveries = %#v, want one queued attempt naming no session", got)
	}
	comment := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Can the reviewer explain this?", "delivery": "btw",
		"mentions": []map[string]any{{"target": roleTarget}},
	}))
	if settled := settledCommentDeliveries(t, database, comment.ID); len(settled) != 1 ||
		settled[0].State != model.DeliveryStateQueued || settled[0].SessionID != nil {
		t.Fatalf("the role mention's attempts = %#v, want one queued attempt naming no session", settled)
	}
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
