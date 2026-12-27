package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestAReleaseOneAttemptsAddresseeIsAnsweredOnBothSides: while this build serves one database
// beside a later release that keeps direct messages as comments, the session that release
// addresses an attempt to may accept it and answer it before any sender names a session on it,
// as that release would let it, and another session may not.
//
// The later release's rows are written by SQL, comments_one_owner dropped in the test's own
// database: three direct posts to S that it carried from messages into comments (a comment with no
// issue and no document and a message of one id), each with its mention, its comment attempt 1,
// the message attempt 1 it mirrored and its comment intent addressed to S, both attempts pending
// and naming no session; and two mirrored messages of this build to S on an issue, each with a
// mention of S and its comment attempt 1 under the message's attempt 1 and its message intent
// addressed to S, both attempts pending and naming no session.
//
// Another session T is refused each first, 403 ACCEPT_FORBIDDEN on the first post's accept and 403
// REPLY_FORBIDDEN on each reply and each error callback, and each attempt then reads as it was.
// Then S's accept is taken (200, accepted by S), S's two replies are taken (201, sent to S with the
// reply), and S's two error callbacks are taken (200, failed by S with the refusal).
func TestAReleaseOneAttemptsAddresseeIsAnsweredOnBothSides(t *testing.T) {
	t.Parallel()
	const addressee, other, refusal = "ses_release1_addressee", "ses_release1_other", "No active model."
	rig := newRoleRouteRepliesPending(t)
	seed := sweepRig{t: t, database: rig.database}
	seed.exec(`alter table comments drop constraint comments_one_owner`)
	type storedAttempt struct{ session, state, reply string }
	untouched := storedAttempt{state: model.DeliveryStatePending}
	messageSide := func(id string) storedAttempt {
		session, state, reply := rig.messageAttempt(t, model.Message{ID: id})
		return storedAttempt{session, state, deref(reply)}
	}
	commentSide := func(id string) storedAttempt {
		session, state, reply := rig.commentAttempt(t, mentionedCommentRead{ID: id})
		return storedAttempt{deref(session), state, deref(reply)}
	}

	accepted := seed.unpinnedCarriedDirectPost(addressee, "Take this as your turn.")
	if response := acceptDelivery(t, rig.handler, accepted, 1, other); response.Code != http.StatusForbidden ||
		responseCode(t, response) != "ACCEPT_FORBIDDEN" {
		t.Errorf("another session's accept of the later release's message attempt: status=%d body=%s, want 403 ACCEPT_FORBIDDEN",
			response.Code, response.Body.String())
	}
	if got := messageSide(accepted); got != untouched {
		t.Errorf("after another session's accept the attempt reads %+v, want it as it was", got)
	}
	if response := acceptDelivery(t, rig.handler, accepted, 1, addressee); response.Code != http.StatusOK {
		t.Errorf("the addressee's accept of the later release's message attempt: status=%d body=%s, want 200",
			response.Code, response.Body.String())
	} else if got := decodeBody[acceptedAttempt](t, response); got.SessionID != addressee || got.AcceptedAt == nil ||
		got.State != model.DeliveryStatePending || got.Body != "Take this as your turn." {
		t.Errorf("the addressee's accept answered %+v, want attempt 1 pending and accepted by %s with the post's body", got, addressee)
	}

	for _, side := range []struct {
		name, route string
		post        func() string
		read        func(id string) storedAttempt
	}{
		{"message", "messages", func() string {
			return seed.unpinnedCarriedDirectPost(addressee, "Please answer on the message side.")
		}, messageSide},
		{"comment", "comments", func() string { return seed.unpinnedMirroredMessage(rig.issue, addressee) }, commentSide},
	} {
		for _, callback := range []struct {
			member, text, state string
			status              int
		}{
			{"body", "Answered by " + addressee, model.DeliveryStateSent, http.StatusCreated},
			{"error", refusal, model.DeliveryStateFailed, http.StatusOK},
		} {
			what := "the " + callback.member + " on the " + side.name + " side"
			post := side.post()
			send := func(session string) *httptest.ResponseRecorder {
				return bearerRequest(t, rig.handler, http.MethodPost, "/api/v1/"+side.route+"/"+post+"/reply", map[string]any{
					"actor": map[string]any{"kind": "session", "id": session}, "attempt": 1, callback.member: callback.text,
				})
			}
			if response := send(other); response.Code != http.StatusForbidden || responseCode(t, response) != "REPLY_FORBIDDEN" {
				t.Errorf("another session's callback, %s: status=%d body=%s, want 403 REPLY_FORBIDDEN", what, response.Code, response.Body.String())
			}
			if got := side.read(post); got != untouched {
				t.Errorf("after another session's callback, %s, the attempt reads %+v, want it as it was", what, got)
			}
			response := send(addressee)
			if response.Code != callback.status {
				t.Errorf("the addressee's callback, %s: status=%d body=%s, want %d", what, response.Code, response.Body.String(), callback.status)
				continue
			}
			answer := decodeBody[struct {
				ID    string `json:"id"`
				Error string `json:"error"`
			}](t, response)
			if want := (storedAttempt{addressee, callback.state, answer.ID}); side.read(post) != want {
				t.Errorf("after the addressee's callback, %s, the attempt reads %+v, want %+v", what, side.read(post), want)
			}
			if callback.member == "error" && answer.Error != refusal {
				t.Errorf("the addressee's callback, %s, answered the error %q, want %q", what, answer.Error, refusal)
			}
		}
	}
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
