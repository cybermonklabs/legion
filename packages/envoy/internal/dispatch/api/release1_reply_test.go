package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestAReleaseOneAttemptsAddresseeIsAnsweredOnBothSides: while this build serves one database
// beside a later release that keeps direct messages as comments, the session that release
// addresses an attempt to may accept it and answer it before any sender names a session on it,
// as that release would let it, and another session may not.
//
// The later release's rows are written by SQL, comments_one_owner dropped in the test's own
// database: two direct posts to S that it carried from messages into comments (a comment with no
// issue and no document and a message of one id), each with its mention, its comment attempt 1,
// the message attempt 1 it mirrored and its comment intent addressed to S, both attempts pending
// and naming no session; and the comment side it mirrored of a message of this build to S on an
// issue, with a mention of S and its comment attempt 1, under the message's attempt 1 and its
// message intent addressed to S, both attempts pending and naming no session.
//
// Another session T is refused each first: 403 ACCEPT_FORBIDDEN on the first post's accept, 403
// REPLY_FORBIDDEN on the second post's message reply and on the mirror's comment reply. Then S's
// accept is taken, 200, and the attempt reads accepted by S; and S's two replies are taken, 201,
// and each attempt reads sent to S with the reply.
func TestAReleaseOneAttemptsAddresseeIsAnsweredOnBothSides(t *testing.T) {
	t.Parallel()
	const addressee, other = "ses_release1_addressee", "ses_release1_other"
	rig := newRoleRouteRepliesPending(t)
	seed := sweepRig{t: t, database: rig.database}
	seed.exec(`alter table comments drop constraint comments_one_owner`)
	accepted := seed.unpinnedCarriedDirectPost(addressee, "Take this as your turn.")
	answered := seed.unpinnedCarriedDirectPost(addressee, "Please answer on the message side.")
	mirrored := seed.unpinnedMirroredMessage(rig.issue, addressee)

	if response := acceptDelivery(t, rig.handler, accepted, 1, other); response.Code != http.StatusForbidden ||
		responseCode(t, response) != "ACCEPT_FORBIDDEN" {
		t.Errorf("another session's accept of the later release's message attempt: status=%d body=%s, want 403 ACCEPT_FORBIDDEN",
			response.Code, response.Body.String())
	}
	if response := acceptDelivery(t, rig.handler, accepted, 1, addressee); response.Code != http.StatusOK {
		t.Errorf("the addressee's accept of the later release's message attempt: status=%d body=%s, want 200",
			response.Code, response.Body.String())
	} else if got := decodeBody[acceptedAttempt](t, response); got.SessionID != addressee || got.AcceptedAt == nil ||
		got.State != model.DeliveryStatePending || got.Body != "Take this as your turn." {
		t.Errorf("the addressee's accept answered %+v, want attempt 1 pending and accepted by %s with the post's body", got, addressee)
	}

	messageReply := func(session string) *httptest.ResponseRecorder {
		return bearerRequest(t, rig.handler, http.MethodPost, "/api/v1/messages/"+answered+"/reply", map[string]any{
			"actor": map[string]any{"kind": "session", "id": session}, "attempt": 1, "body": "Answered by " + session,
		})
	}
	if response := messageReply(other); !refusedReply(response) {
		t.Errorf("another session's message reply to the later release's attempt: status=%d body=%s, want 403 REPLY_FORBIDDEN",
			response.Code, response.Body.String())
	}
	if response := messageReply(addressee); response.Code != http.StatusCreated {
		t.Errorf("the addressee's message reply to the later release's attempt: status=%d body=%s, want 201",
			response.Code, response.Body.String())
	} else {
		reply := decodeBody[roleRouteMessageReply](t, response)
		if session, state, replyID := rig.messageAttempt(t, model.Message{ID: answered}); session != addressee ||
			state != model.DeliveryStateSent || replyID == nil || *replyID != reply.ID {
			t.Errorf("the answered message attempt reads session %q state %q reply %v, want sent to %s with reply %s",
				session, state, replyID, addressee, reply.ID)
		}
	}

	commentReply := func(session string) *httptest.ResponseRecorder {
		return bearerRequest(t, rig.handler, http.MethodPost, "/api/v1/comments/"+mirrored+"/reply", map[string]any{
			"actor": map[string]any{"kind": "session", "id": session}, "attempt": 1, "body": "Answered by " + session,
		})
	}
	if response := commentReply(other); !refusedReply(response) {
		t.Errorf("another session's comment reply to the later release's mirror: status=%d body=%s, want 403 REPLY_FORBIDDEN",
			response.Code, response.Body.String())
	}
	if response := commentReply(addressee); response.Code != http.StatusCreated {
		t.Errorf("the addressee's comment reply to the later release's mirror: status=%d body=%s, want 201",
			response.Code, response.Body.String())
	} else {
		reply := decodeBody[mentionedCommentRead](t, response)
		if session, state, replyID := rig.commentAttempt(t, mentionedCommentRead{ID: mirrored}); session == nil ||
			*session != addressee || state != model.DeliveryStateSent || replyID == nil || *replyID != reply.ID {
			t.Errorf("the answered mirror attempt reads session %v state %q reply %v, want sent to %s with reply %s",
				session, state, replyID, addressee, reply.ID)
		}
	}
}

func refusedReply(response *httptest.ResponseRecorder) bool {
	return response.Code == http.StatusForbidden && strings.Contains(response.Body.String(), `"code":"REPLY_FORBIDDEN"`)
}

func (rig sweepRig) unpinnedCarriedDirectPost(session, body string) string {
	rig.t.Helper()
	var post string
	if err := rig.database.Pool.QueryRow(context.Background(), `
		insert into comments (issue_key, artifact_id, author, body) values (null, null, '{"kind":"user","id":"alice"}', $1)
		returning id::text
	`, body).Scan(&post); err != nil {
		rig.t.Fatalf("write the carried direct post: %v", err)
	}
	target := "session:" + session
	rig.exec(`
		insert into messages (id, issue_key, author, body, target)
		select id, null, author, body, $2 from comments where id = $1
	`, post, target)
	rig.exec(`insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer')`, post, target)
	rig.exec(`
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, requested_by)
		values ($1, $2, 1, 'steer', null, 'pending', '{"kind":"user","id":"alice"}')
	`, post, target)
	rig.exec(`
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
		                              dedupe_id, claimed_at, created_at)
		select 'comment', d.comment_id, d.target, d.attempt, 'agent:' || $2, $2, 'mention', d.delivery,
		       $3, d.claimed_at, d.created_at
		from comment_deliveries d where d.comment_id = $1
	`, post, session, model.MessageIdempotencyKey(post, "steer"))
	rig.mirrorCommentAttempt(post, 1)
	return post
}

func (rig sweepRig) unpinnedMirroredMessage(issue, session string) string {
	rig.t.Helper()
	target := "session:" + session
	var message string
	if err := rig.database.Pool.QueryRow(context.Background(), `
		insert into messages (issue_key, author, body, target)
		values ($1, '{"kind":"user","id":"alice"}', 'A message of this build to ' || $2 || '.', $3)
		returning id::text
	`, issue, session, target).Scan(&message); err != nil {
		rig.t.Fatalf("write the message of this build: %v", err)
	}
	rig.exec(`
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by)
		values ($1, 1, 'steer', '', 'pending', '{"kind":"user","id":"alice"}')
	`, message)
	rig.exec(`
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
		                              dedupe_id, claimed_at, created_at)
		select 'message', d.message_id, $3, d.attempt, 'issue:' || $2, $4, 'direct', d.delivery,
		       d.message_id::text || ':' || d.delivery, d.claimed_at, d.created_at
		from message_deliveries d where d.message_id = $1
	`, message, issue, target, session)
	rig.exec(`insert into comments (id, issue_key, author, body) select id, issue_key, author, body from messages where id = $1`, message)
	rig.exec(`insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer')`, message, target)
	rig.exec(`
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at, created_at, requested_by)
		select message_id, $2, attempt, delivery, nullif(session_id, ''), state, claimed_at, created_at, requested_by
		from message_deliveries where message_id = $1
	`, message, target)
	return message
}
