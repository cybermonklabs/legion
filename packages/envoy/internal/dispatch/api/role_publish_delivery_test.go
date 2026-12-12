package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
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

// A role publish may reach a stopped session its writer cannot see. Its stored receipt keeps
// the reached session and its title, but each event feed and the live socket's relay and replay
// answer them only to a reader who sees that session, as they answer every other delivery receipt.
func TestARolePublishReceiptNamesOnlyAReachedSessionItsReaderSees(t *testing.T) {
	t.Parallel()
	const title = "The stopped planner of OTHER"
	w := newRolePublishWorld(t)
	w.privateProject(t, "OTHER")
	placeSessions(t, w.database, "OTHER", stoppedNewest)
	if _, err := w.database.Pool.Exec(t.Context(), `insert into session_projects_filled default values on conflict do nothing`); err != nil {
		t.Fatalf("mark the session projects filled: %v", err)
	}
	if _, err := w.database.Pool.Exec(t.Context(),
		`insert into session_titles (session_id, title, titled_at) values ($1, $2, now())`, stoppedNewest, title,
	); err != nil {
		t.Fatalf("record %s's title: %v", stoppedNewest, err)
	}
	if response := dispatchRequest(t, w.handler, http.MethodGet, "/api/v1/projects/OTHER", nil, rlsMember); response.Code != http.StatusNotFound {
		t.Fatalf("the writer reads OTHER with status %d, want 404: the row proves nothing: %s", response.Code, response.Body.String())
	}
	readers := []struct {
		login, session, title string
	}{
		{login: rlsMember},
		{login: rlsOwner, session: stoppedNewest, title: title},
	}
	readerServer := &rlsServer{handler: w.handler, served: w.served, deps: w.deps, database: w.database}
	origin, _ := serveSockets(t, readerServer)
	since := eventHead(t, w.database)
	live := map[string]*socketClient{}
	for _, reader := range readers {
		live[reader.login] = openLiveSocketAt(t, gws.DefaultDialer, origin+liveSocketPattern+"?web_build=dev", asUser(reader.login)).servedBy(w.database).read()
		subscribeEvents(t, live[reader.login], "e", nil)
	}

	message := createIssueMessage(t, w.handler, w.issue, map[string]any{
		"body": "Who planned this?", "target": "role:" + handedOffRole, "delivery": "aside",
	}, rlsMember)
	requireHandedOffTo(t, w.listener, stoppedNewest, 1)
	attempt := readAttemptOne(t, w.database, "message_deliveries", "message_id", message.ID)
	if attempt.state != model.DeliveryStateSent || attempt.session != stoppedNewest {
		t.Fatalf("the role publish's stored attempt = %+v, want sent to %s: the row proves nothing", attempt, stoppedNewest)
	}
	if state, session, named := messageReceipt(t, w.database, message.ID); state != model.DeliveryStateSent || session != stoppedNewest || named != title {
		t.Fatalf("the stored role-publish receipt names %s to %q titled %q, want sent to %s titled %q", state, session, named, stoppedNewest, title)
	}

	marker := readerServer.retitleIssue(t, w.issue, "The role publish has its receipt")
	for _, reader := range readers {
		check := func(what, session, named string) {
			if session != reader.session || named != reader.title {
				t.Errorf("%s as %s: role-publish receipt session_id=%q title=%q, want session_id=%q title=%q",
					what, reader.login, session, named, reader.session, reader.title)
			}
		}
		relayed := feedUntil(t, live[reader.login], "e", marker)
		requireMarker(t, "the role-publish receipt relayed to "+reader.login, relayed)
		replay := openLiveSocketAt(t, gws.DefaultDialer, origin+liveSocketPattern+"?web_build=dev", asUser(reader.login)).servedBy(w.database).read()
		subscribeEvents(t, replay, "e", &since)
		replayed := feedUntil(t, replay, "e", marker)
		requireMarker(t, "the role-publish receipt replayed to "+reader.login, replayed)
		for _, socket := range []struct {
			name string
			read feedRead
		}{{"the live socket's relay", relayed}, {"the live socket's replay", replayed}} {
			receipts := payloadsOf(t, socket.read.events, "message.delivery", message.ID)
			if len(receipts) != 1 {
				t.Fatalf("%s to %s carries %d role-publish receipts, want one", socket.name, reader.login, len(receipts))
			}
			var receipt model.MessageDeliveryEventPayload
			if err := json.Unmarshal(receipts[0], &receipt); err != nil {
				t.Fatalf("decode %s's receipt: %v", socket.name, err)
			}
			check(socket.name, receipt.SessionID, receipt.Title)
		}
		for _, list := range []sightList{
			{version: "v1", target: "/api/v1/issues/" + w.issue + "/events"},
			{version: "v2", target: "/api/v2/issues/" + w.issue + "/events"},
			{version: "v1", target: "/api/v1/events/log"},
			{version: "v2", target: "/api/v2/events"},
		} {
			response := dispatchRequest(t, w.handler, http.MethodGet, list.target, nil, reader.login)
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s as %s: status %d body %s, want 200", list.target, reader.login, response.Code, response.Body.String())
			}
			receipts := payloadsAbout(feedEvents(t, list, response), "message.delivery", "message_id", message.ID)
			if len(receipts) != 1 {
				t.Fatalf("GET %s as %s answers %d role-publish receipts, want one: %s", list.target, reader.login, len(receipts), response.Body.String())
			}
			session, _ := receipts[0]["session_id"].(string)
			named, _ := receipts[0]["title"].(string)
			check("GET "+list.target, session, named)
		}
	}
	if state, session, named := messageReceipt(t, w.database, message.ID); state != model.DeliveryStateSent || session != stoppedNewest || named != title {
		t.Errorf("the reader masks changed the stored role-publish receipt to %s, %q, %q", state, session, named)
	}
	if after := readAttemptOne(t, w.database, "message_deliveries", "message_id", message.ID); after != attempt {
		t.Errorf("the reader masks changed the stored role-publish attempt from %+v to %+v", attempt, after)
	}
}

// A person's message and mention of a role whose read answers answering true are each published on
// the role's topic, kept, from Dispatch, under its own key, naming no session and the post it
// delivers, and each attempt records what the listener's answer says: its 202, kept for the role's
// first holder, queued with the kept copy's envelope and no session; its 200 naming the role's
// stopped agent as recipient, or a live holder that claimed the role meanwhile, sent to that
// session, the message's receipt naming no title where Dispatch's own read has none; its 404,
// failed with the listener's no-holder answer. A role whose read leaves answering out keeps that
// answer, and nothing is published.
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
			name: "control: its project not answering", role: handedOffRole, notAnswering: true,
			wantState: model.DeliveryStateFailed, wantFailure: "no holder for role " + handedOffRole,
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
			envelopeLike := func(envelope *string) bool {
				if tc.wantEnvelope == "" {
					return envelope == nil
				}
				return envelope != nil && strings.HasPrefix(*envelope, tc.wantEnvelope)
			}

			message := createIssueMessage(t, handler, issue.Key, map[string]any{
				"body": "Who holds this?", "target": roleTarget, "delivery": "aside",
			}, "alice")
			if got := message.Deliveries; len(got) != 1 || got[0].State != tc.wantState || got[0].SessionID != tc.wantSession ||
				deref(got[0].Error) != tc.wantFailure || !envelopeLike(got[0].EnvelopeID) {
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
			if len(settled) != 1 || settled[0].State != tc.wantState || deref(settled[0].SessionID) != tc.wantSession ||
				deref(settled[0].Error) != tc.wantFailure || !envelopeLike(settled[0].EnvelopeID) {
				t.Fatalf("the role mention's attempts = %#v, want one %s attempt to %q failing %q with an envelope %q",
					settled, tc.wantState, tc.wantSession, tc.wantFailure, tc.wantEnvelope)
			}
			if row, want := commentAttemptRow(t, database, comment.ID, roleTarget, 1),
				tc.wantState+"/"+tc.wantFailure+"//"+tc.wantSession; row != want {
				t.Fatalf("the role mention's attempt row = %q, want %q", row, want)
			}

			published := listener.published()
			if !tc.published {
				if len(published) != 0 {
					t.Fatalf("listener publishes = %#v, want none", published)
				}
			} else {
				if len(published) != 2 {
					t.Fatalf("listener publishes = %#v, want the message's and the mention's", published)
				}
				for i, want := range []struct{ key, expectsReply, mode, postKind, postID string }{
					{key: message.ID + ":aside", expectsReply: "optional", mode: "aside", postKind: "message", postID: message.ID},
					{key: model.CommentMentionIdempotencyKey(comment.ID, roleTarget, "btw"), expectsReply: "required", mode: "btw", postKind: "comment", postID: comment.ID},
				} {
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

// A publish for a role no live session holds names no session, so no session's sight
// (access.SessionSeesProjectClause) judges whoever takes the role's copy. A closing or private
// project requires private transport, which a role publish cannot select (dispatchenvoy.RolePublishInput).
// For a post of a project, private visibility or a person's limited membership can also let a
// sight rule refuse a session. In either case Dispatch publishes nothing for the role, and the
// attempt waits for a holder, whose sight then judges it as every send to a session is judged
// (publishForRole, sightMayRefuse). No route creates a role post on no issue, so a role publish is
// always of a post with a project.

// rolePublishWorld is the world of the rows that judge whether a post is published for a role no
// session holds: a server pointed at the stand-in listener of stopped agents
// (stoppedAgentListener), which records every publish and send and names roleHolder as a role's
// live holder once a row sets it; the server itself, whose delivery sweep a row runs; and alice's
// issue of the project TEST.
type rolePublishWorld struct {
	handler  http.Handler
	database *store.Store
	deps     Deps
	served   *server
	listener *stoppedAgentListener
	issue    string
}

func newRolePublishWorld(t *testing.T) *rolePublishWorld {
	t.Helper()
	listener := newStoppedAgentListener(t)
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL})
	issue := createInteractionIssue(t, handler, "TEST", "A post for a role", "before")
	return &rolePublishWorld{handler: handler, database: database, deps: deps, served: served, listener: listener, issue: issue.Key}
}

// privateProject makes project private, alice its owner (makeRLSPrivate), creating it first unless
// it is TEST, which holds the world's issue.
func (w *rolePublishWorld) privateProject(t *testing.T, project string) {
	t.Helper()
	if project != "TEST" {
		if response := dispatchRequest(t, w.handler, http.MethodPost, "/api/v1/projects", map[string]string{
			"key": project, "name": project + " project",
		}, "alice"); response.Code != http.StatusCreated {
			t.Fatalf("create project %s: status=%d body=%s", project, response.Code, response.Body.String())
		}
	}
	makeRLSPrivate(t, w.database, w.deps.Events, project)
}

// limitedMember makes una a limited member, whose sessions see only the projects she is listed on.
func (w *rolePublishWorld) limitedMember(t *testing.T) {
	t.Helper()
	if _, err := w.database.Pool.Exec(t.Context(), `insert into people (email, member_kind) values ('una', 'restricted')`); err != nil {
		t.Fatalf("make una a limited member: %v", err)
	}
}

// rolePosts is alice's message to a role on the world's issue and her comment mentioning it.
type rolePosts struct{ message, comment string }

// postToRole writes alice's message to role and her comment mentioning role, and returns them once
// the mention's sender has made its send: the mention's attempt settled, or pending with its claim
// given back. The message's own request makes its send before it answers, and the comment's
// attempt is claimed from the commit that writes it until its sender settles it or gives it back.
func (w *rolePublishWorld) postToRole(t *testing.T, role string) rolePosts {
	t.Helper()
	target := "role:" + role
	message := createIssueMessage(t, w.handler, w.issue, map[string]any{
		"body": "Who holds this?", "target": target, "delivery": "aside",
	}, "alice")
	comment := decodeMentionedComment(t, postMentionedComment(t, w.handler, w.issue, map[string]any{
		"body": "Can the role explain this?", "delivery": "btw", "mentions": []map[string]any{{"target": target}},
	}))
	testwait.Until(t, "comment "+comment.ID+"'s mention sender to make its send", func() (struct{}, bool) {
		attempt := readAttemptOne(t, w.database, "comment_deliveries", "comment_id", comment.ID)
		return struct{}{}, attempt.state != model.DeliveryStatePending || !attempt.claimed
	})
	return rolePosts{message: message.ID, comment: comment.ID}
}

// each calls check with the name of each of posts and its attempt 1.
func (posts rolePosts) each(t *testing.T, database *store.Store, check func(name string, attempt attemptOne)) {
	t.Helper()
	check("the message", readAttemptOne(t, database, "message_deliveries", "message_id", posts.message))
	check("the mention", readAttemptOne(t, database, "comment_deliveries", "comment_id", posts.comment))
}

// sweep makes attempt 1 of each of posts owed, created age ago with its claim lapsed as long
// (strandStoredAttempt), and runs one pass of the delivery sweep (runSweep).
func (w *rolePublishWorld) sweep(t *testing.T, posts rolePosts, age string) {
	t.Helper()
	strandStoredAttempt(t, w.database, "message_deliveries", "message_id", posts.message, age, age)
	strandStoredAttempt(t, w.database, "comment_deliveries", "comment_id", posts.comment, age, age)
	w.runSweep(t)
}

// runSweep runs one pass of the delivery sweep, which sends every owed attempt and returns once
// each has settled or waits again.
func (w *rolePublishWorld) runSweep(t *testing.T) {
	t.Helper()
	if err := w.served.resumeOwedDeliveries(store.WithSystemWork(t.Context())); err != nil {
		t.Fatalf("the delivery sweep: %v", err)
	}
}

// attemptOne is attempt 1 of a message or a comment's mention: its state, its error and its
// session, "" for none, and whether a sender holds its claim.
type attemptOne struct {
	state, failure, session string
	claimed                 bool
}

// readAttemptOne reads attempt 1 of the message or comment id from table (message_deliveries or
// comment_deliveries) by column.
func readAttemptOne(t *testing.T, database *store.Store, table, column, id string) attemptOne {
	t.Helper()
	var attempt attemptOne
	if err := database.Pool.QueryRow(t.Context(), `
		select state, coalesce(error, ''), coalesce(session_id, ''), claimed_at is not null
		from `+table+` where `+column+` = $1 and attempt = 1
	`, id).Scan(&attempt.state, &attempt.failure, &attempt.session, &attempt.claimed); err != nil {
		t.Fatalf("read attempt 1 of %s %s: %v", table, id, err)
	}
	return attempt
}

// requireWaiting fails t unless attempt 1 of each of posts waits for a holder of the role as a send
// the listener refused role_not_kept waits (awaitRoleHolder, awaitMentionRoleHolder): pending and
// claimed by no sender, so the delivery sweep sends it again, with no error and no session.
func requireWaiting(t *testing.T, database *store.Store, posts rolePosts) {
	t.Helper()
	posts.each(t, database, func(name string, attempt attemptOne) {
		if attempt != (attemptOne{state: model.DeliveryStatePending}) {
			t.Fatalf("%s's attempt = %+v, want it pending and unclaimed with no error and no session, waiting for the role's holder", name, attempt)
		}
	})
}

// While a sight rule could refuse a session a post - its project private, a person a limited
// member while every project is public, or another project private beside a limited member - a
// message and a mention of a role no session holds, whose role read says its project answers, are
// published for nobody: the listener takes no publish and no send. Each attempt waits for a holder
// of the role, pending and unclaimed with no error and no session, and once it is older than that
// wait (roleHolderWait) the delivery sweep's try settles it failed with the listener's no-holder
// answer and no session, as a role whose read names no Legion daemon fails (unheldRoleTarget), and
// still publishes nothing.
func TestAPostASightRuleCouldRefuseIsNotPublishedForARoleNoSessionHolds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		refuses func(*testing.T, *rolePublishWorld)
	}{
		{name: "its project private", refuses: func(t *testing.T, w *rolePublishWorld) { w.privateProject(t, "TEST") }},
		{name: "a limited member while every project is public", refuses: func(t *testing.T, w *rolePublishWorld) { w.limitedMember(t) }},
		{name: "another project private beside a limited member", refuses: func(t *testing.T, w *rolePublishWorld) {
			w.privateProject(t, "OTHER")
			w.limitedMember(t)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newRolePublishWorld(t)
			tc.refuses(t, w)
			posts := w.postToRole(t, unstartedRole)
			if published := w.listener.published(); len(published) != 0 {
				t.Fatalf("listener publishes = %#v, want none: no session's sight judges a publish for the role", published)
			}
			requireWaiting(t, w.database, posts)

			w.sweep(t, posts, "'2 hours'")
			noHolder := "no holder for role " + unstartedRole
			posts.each(t, w.database, func(name string, attempt attemptOne) {
				if attempt.state != model.DeliveryStateFailed || attempt.failure != noHolder || attempt.session != "" {
					t.Fatalf("%s's attempt past the wait = %+v, want it failed %q with no session", name, attempt, noHolder)
				}
			})
			if published, sent := w.listener.published(), w.listener.sent(); len(published) != 0 || len(sent) != 0 {
				t.Fatalf("the listener took publishes %#v and sends %v, want none", published, sent)
			}
		})
	}
}

// A session that takes the role while a private project's post waits for its holder, and that
// sees the project - its credential's list names it, the list of the broker-issued token that
// proved it (session_token_projects), since the listener lists it with none - is sent the post: the
// delivery sweep's next try finds the role's live holder, judges its sight as every send to a
// session is judged (withheldFromDelivery, withheldFromMessage), and sends the message and the
// mention to it, each attempt recorded sent there. Nothing is published.
func TestAHolderThatSeesAWaitingPostsProjectIsSentItOnceItTakesTheRole(t *testing.T) {
	t.Parallel()
	const holder = "ses-role-sees-test"
	w := newRolePublishWorld(t)
	w.privateProject(t, "TEST")
	if err := access.RecordTokenProjects(t.Context(), w.database.Pool, holder, []string{"TEST"}, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("record %s's token list: %v", holder, err)
	}
	posts := w.postToRole(t, unstartedRole)
	requireWaiting(t, w.database, posts)

	w.listener.roleHolder.Store(new(holder))
	w.sweep(t, posts, "'10 minutes'")
	posts.each(t, w.database, func(name string, attempt attemptOne) {
		if attempt.state != model.DeliveryStateSent || attempt.failure != "" || attempt.session != holder {
			t.Fatalf("%s's attempt once %s took the role = %+v, want it sent to %s", name, holder, attempt, holder)
		}
	})
	if sent := w.listener.sent(); len(sent) != 2 || sent[0] != holder || sent[1] != holder {
		t.Fatalf("listener sends = %v, want the message and the mention sent to %s", sent, holder)
	}
	if published := w.listener.published(); len(published) != 0 {
		t.Fatalf("listener publishes = %#v, want none", published)
	}
}

// A session that takes the role while a private project's post waits for its holder, and that
// does not see the project - no list of its credential names it - is sent nothing: the delivery
// sweep's next try withholds each attempt as it withholds any send to a session that does not see
// the project, failed under deliverymask.ProjectWithheldPrefix naming the holder and the project.
// Nothing is published.
func TestAHolderThatDoesNotSeeAWaitingPostsProjectIsSentNothingOnceItTakesTheRole(t *testing.T) {
	t.Parallel()
	const holder = "ses-role-blind-test"
	w := newRolePublishWorld(t)
	w.privateProject(t, "TEST")
	posts := w.postToRole(t, unstartedRole)
	requireWaiting(t, w.database, posts)

	w.listener.roleHolder.Store(new(holder))
	w.sweep(t, posts, "'10 minutes'")
	posts.each(t, w.database, func(name string, attempt attemptOne) {
		if attempt.state != model.DeliveryStateFailed || !withholds(attempt.failure, holder, "TEST") {
			t.Fatalf("%s's attempt once %s took the role = %+v, want it failed as withheld from %s, naming it and TEST", name, holder, attempt, holder)
		}
	})
	if published, sent := w.listener.published(), w.listener.sent(); len(published) != 0 || len(sent) != 0 {
		t.Fatalf("the listener took publishes %#v and sends %v, want none", published, sent)
	}
}

// With no closing or private project for its post and no limited member, no sight rule could
// refuse a session a post, so a message and a mention of a role no session holds, whose role read
// says its project answers, are published for the role's next holder as main publishes them: each
// on the role's topic, kept and naming its post, and each attempt queued with no session. So they
// are where every project is public, and where another project is private, which the pair a claim
// reads cannot tell from a limited member (deliverymask.Limits.Hides), so the post's own project
// is read (access.SightMayWithholdSQL).
func TestAPostNoSightRuleCouldRefuseIsPublishedForARoleNoSessionHolds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		setup func(*testing.T, *rolePublishWorld)
	}{
		{name: "every project public", setup: func(*testing.T, *rolePublishWorld) {}},
		{name: "another project private", setup: func(t *testing.T, w *rolePublishWorld) { w.privateProject(t, "OTHER") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newRolePublishWorld(t)
			tc.setup(t, w)
			posts := w.postToRole(t, unstartedRole)
			published := w.listener.published()
			if len(published) != 2 {
				t.Fatalf("listener publishes = %#v, want the message's and the mention's", published)
			}
			for i, want := range []struct{ kind, id string }{{kind: "message", id: posts.message}, {kind: "comment", id: posts.comment}} {
				got := published[i]
				post, _ := got["dispatch_post"].(map[string]any)
				if got["topic"] != contracts.RoleTopicPrefix+unstartedRole || got["keep"] != true || post["kind"] != want.kind || post["id"] != want.id {
					t.Fatalf("publish %d = %#v, want it on the role's topic, kept, naming the %s %s", i, got, want.kind, want.id)
				}
			}
			posts.each(t, w.database, func(name string, attempt attemptOne) {
				if attempt.state != model.DeliveryStateQueued || attempt.failure != "" || attempt.session != "" {
					t.Fatalf("%s's attempt = %+v, want it queued with no session, kept for the role", name, attempt)
				}
			})
			if sent := w.listener.sent(); len(sent) != 0 {
				t.Fatalf("listener sends = %v, want none", sent)
			}
		})
	}
}
