package api

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A delete of a post settles each pending attempt this build sends of it and leaves pending each
// one the later release's rows name, which that release settles. Each post is a message of this
// build to s1 with the later release's mirror of it as a comment, and a pending pair on each side
// (mirroredPendingPair): message attempt 1 and comment attempt 2 are this build's, and comment
// attempt 1 and message attempt 2 the later release's, each named by the other side's intent.
//
// DELETE /api/v1/comments/{id} answers comment attempt 1 pending and comment attempt 2 failed with
// the delete's cause, and DELETE /api/v1/messages/{id} message attempt 1 failed with that cause and
// message attempt 2 pending. Each leaves its rows as it answers them, appends one delivery
// receipt, the failed attempt's, with that cause, and leaves the later release's attempt, its
// claim included, and the intent that names it as they were. A post the later release carried,
// with no comment.created, whose every pending attempt is that release's (laterRetriedCarriedPost):
// a delete of it as a comment or as a message leaves each of them and each intent as they were, and
// appends no receipt.
func TestADeleteSettlesOnlyThisBuildsPendingAttempts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database := newTestHandlerWithStore(t)
	issue := createTestIssue(t, handler, "DELPAIR", "Deletes beside a later release")
	s1, cause := "s1", endedByThePostsDelete

	t.Run("comment", func(t *testing.T) {
		comment := sweepRig{t: t, database: database}.mirroredPendingPair(issue)
		answer := deleteBesideTheLaterRelease[model.Comment](t, handler, database, "/api/v1/comments/", comment,
			`select 'comment attempt 1', coalesce(string_agg(to_jsonb(d)::text, E'\n'), '') from comment_deliveries d
			 where d.comment_id = any($1::uuid[]) and d.attempt = 1`,
			`select 'its message intent', coalesce(string_agg(to_jsonb(i)::text, E'\n'), '') from delivery_intents i
			 where i.post_id = any($1::uuid[]) and i.post_kind = 'message' and i.attempt = 1`)
		if got, want := attemptsJSON(t, answer.Deliveries), attemptsJSON(t, []model.CommentDelivery{
			{CommentID: comment, Target: "session:s1", Attempt: 1, Delivery: "steer", SessionID: &s1, State: "pending"},
			{CommentID: comment, Target: "session:s1", Attempt: 2, Delivery: "aside", SessionID: &s1, State: "failed", Error: &cause},
		}); got != want {
			t.Errorf("the delete answered the comment's attempts\n%s\nwant\n%s", got, want)
		}
		var attempts string
		if err := database.Pool.QueryRow(ctx, `
			select string_agg(attempt || ' ' || state || coalesce(' ' || error, ''), ', ' order by target, attempt)
			from comment_deliveries where comment_id = $1
		`, comment).Scan(&attempts); err != nil {
			t.Fatalf("read the comment's attempts: %v", err)
		}
		if want := "1 pending, 2 failed " + cause; attempts != want {
			t.Errorf("after the delete the comment's attempts read %q, want %q", attempts, want)
		}
		var receipt model.CommentDeliveryEventPayload
		onlyDeliveryReceipt(t, database, comment, "comment.delivery", &receipt)
		if got, want := asJSON(t, receipt), asJSON(t, model.CommentDeliveryEventPayload{
			CommentID: comment, Target: "session:s1", Attempt: 2, Delivery: "aside", SessionID: &s1, State: "failed", Error: cause,
		}); got != want {
			t.Errorf("the delete's comment.delivery receipt is\n%s\nwant\n%s", got, want)
		}
	})

	t.Run("message", func(t *testing.T) {
		message := sweepRig{t: t, database: database}.mirroredPendingPair(issue)
		answer := deleteBesideTheLaterRelease[model.Message](t, handler, database, "/api/v1/messages/", message,
			`select 'message attempt 2', coalesce(string_agg(to_jsonb(d)::text, E'\n'), '') from message_deliveries d
			 where d.message_id = any($1::uuid[]) and d.attempt = 2`,
			`select 'its comment intent', coalesce(string_agg(to_jsonb(i)::text, E'\n'), '') from delivery_intents i
			 where i.post_id = any($1::uuid[]) and i.post_kind = 'comment' and i.attempt = 2`)
		alice := &model.Actor{Kind: "user", ID: "alice"}
		if got, want := attemptsJSON(t, answer.Deliveries), attemptsJSON(t, []model.MessageDelivery{
			{MessageID: message, Attempt: 1, Delivery: "steer", SessionID: "s1", State: "failed", Error: &cause, RequestedBy: alice},
			{MessageID: message, Attempt: 2, Delivery: "aside", SessionID: "s1", State: "pending", RequestedBy: alice},
		}); got != want {
			t.Errorf("the delete answered the message's attempts\n%s\nwant\n%s", got, want)
		}
		var attempts string
		if err := database.Pool.QueryRow(ctx, `
			select string_agg(attempt || ' ' || state || coalesce(' ' || error, ''), ', ' order by attempt)
			from message_deliveries where message_id = $1
		`, message).Scan(&attempts); err != nil {
			t.Fatalf("read the message's attempts: %v", err)
		}
		if want := "1 failed " + cause + ", 2 pending"; attempts != want {
			t.Errorf("after the delete the message's attempts read %q, want %q", attempts, want)
		}
		var receipt model.MessageDeliveryEventPayload
		onlyDeliveryReceipt(t, database, message, "message.delivery", &receipt)
		if got, want := asJSON(t, receipt), asJSON(t, model.MessageDeliveryEventPayload{
			MessageID: message, Attempt: 1, Delivery: "steer", SessionID: "s1", Target: "session:s1", State: "failed", Error: cause,
		}); got != want {
			t.Errorf("the delete's message.delivery receipt is\n%s\nwant\n%s", got, want)
		}
	})

	t.Run("carried", func(t *testing.T) {
		rig := sweepRig{t: t, database: database}
		for _, route := range []string{"/api/v1/comments/", "/api/v1/messages/"} {
			post := rig.laterRetriedCarriedPost(issue, "10 minutes", "aside")
			deleteBesideTheLaterRelease[json.RawMessage](t, handler, database, route, post,
				`select 'its attempts', coalesce(string_agg(row::text, E'\n' order by row::text), '') from (
					select to_jsonb(c) as row from comment_deliveries c where c.comment_id = any($1::uuid[])
					union all
					select to_jsonb(m) from message_deliveries m where m.message_id = any($1::uuid[])) attempts`,
				`select 'its intents', coalesce(string_agg(to_jsonb(i)::text, E'\n' order by i.post_kind, i.attempt), '')
				 from delivery_intents i where i.post_id = any($1::uuid[])`)
			if receipts := deliveryReceipts(t, database, post); len(receipts) != 0 {
				t.Errorf("DELETE %s%s of a post the later release carried appended the delivery receipts %+v, want none", route, post, receipts)
			}
		}
	})
}

// mirroredPendingPair writes a message of alice's on issue to s1 and the later release's mirror of
// it, with a pending pair of attempts on each side. Message attempt 1, in steer, is this build's,
// pending under its message intent's claim, and the mirror - the comment of the same id, under a
// comment.created of its own, with its mention of s1 in steer - holds that release's copy of it as
// comment attempt 1. That release then took up a Retry in aside on the comment side, comment
// attempt 2, pending under its comment intent's claim, which this build relays as its own for a
// comment with a comment.created, and copied it to the message side as message attempt 2. So on
// each side the attempt the other side's intent names is the later release's
// (model.LaterReleaseCommentAttemptSQL, model.LaterReleaseMessageAttemptSQL), and the other one
// this build's. It answers the post's id.
func (rig sweepRig) mirroredPendingPair(issue string) string {
	rig.t.Helper()
	var post string
	if err := rig.database.Pool.QueryRow(context.Background(), `
		insert into messages (issue_key, author, body, target)
		values ($1, '{"kind":"user","id":"alice"}', 'A message of this build to s1, mirrored into comments.', 'session:s1')
		returning id::text
	`, issue).Scan(&post); err != nil {
		rig.t.Fatalf("write the message: %v", err)
	}
	rig.exec(`
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, created_at, requested_by)
		values ($1, 1, 'steer', 's1', 'pending', now() - interval '5 minutes', now() - interval '5 minutes',
		        '{"kind":"user","id":"alice"}')
	`, post)
	rig.exec(`
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
		                              dedupe_id, claimed_at, created_at)
		select 'message', d.message_id, 'session:s1', d.attempt, 'issue:' || $2, 's1', 'direct', d.delivery,
		       d.message_id::text || ':' || d.delivery, d.claimed_at, d.created_at
		from message_deliveries d where d.message_id = $1
	`, post, issue)
	rig.exec(`insert into comments (id, issue_key, author, body) select id, issue_key, author, body from messages where id = $1`, post)
	insertEventRow(rig.t, rig.database, issue, "comment.created", `{"kind":"user","id":"alice"}`, `{"id":"`+post+`"}`, time.Now())
	rig.exec(`insert into comment_mentions (comment_id, target, delivery) values ($1, 'session:s1', 'steer')`, post)
	rig.mirrorMessageAttempt(post, 1)
	rig.exec(`
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at, created_at, requested_by)
		values ($1, 'session:s1', 2, 'aside', 's1', 'pending', now() - interval '4 minutes', now() - interval '4 minutes',
		        '{"kind":"user","id":"alice"}')
	`, post)
	rig.exec(`
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
		                              dedupe_id, claimed_at, created_at)
		select 'comment', d.comment_id, d.target, d.attempt, 'issue:' || $2, 's1', 'mention', d.delivery,
		       d.comment_id::text || ':session:s1:steer', d.claimed_at, d.created_at
		from comment_deliveries d where d.comment_id = $1 and d.attempt = 2
	`, post, issue)
	rig.exec(`
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, created_at, requested_by)
		select comment_id, attempt, delivery, session_id, state, claimed_at, created_at, requested_by
		from comment_deliveries where comment_id = $1 and attempt = 2
	`, post)
	return post
}

// deleteBesideTheLaterRelease sends DELETE route+post as alice, fails t unless it answers 200 and
// each of laterRows, a read of the later release's rows of post that storetest.LaterReleaseRows
// takes, reads after it as it read before it, and answers what the delete answered.
func deleteBesideTheLaterRelease[T any](
	t *testing.T, handler http.Handler, database *store.Store, route, post string, laterRows ...string,
) T {
	t.Helper()
	before := storetest.LaterReleaseRows(t, database, []string{post}, laterRows...)
	deleted := dispatchRequest(t, handler, http.MethodDelete, route+post, nil, "alice")
	if deleted.Code != http.StatusOK {
		t.Fatalf("DELETE %s%s: status=%d body=%s, want 200", route, post, deleted.Code, deleted.Body.String())
	}
	if after := storetest.LaterReleaseRows(t, database, []string{post}, laterRows...); !maps.Equal(after, before) {
		t.Errorf("DELETE %s%s changed the later release's attempt or the intent that names it:\n%s",
			route, post, storetest.LaterReleaseDiff(before, after))
	}
	return decodeBody[T](t, deleted)
}

// onlyDeliveryReceipt fails t unless the delivery receipts of post are one event of eventType, and
// decodes that event's payload into payload.
func onlyDeliveryReceipt(t *testing.T, database *store.Store, post, eventType string, payload any) {
	t.Helper()
	receipts := deliveryReceipts(t, database, post)
	if len(receipts) != 1 || receipts[0].Type != eventType {
		t.Fatalf("the delete appended the delivery receipts %+v, want one %s", receipts, eventType)
	}
	if err := json.Unmarshal([]byte(receipts[0].Payload), payload); err != nil {
		t.Fatalf("decode the %s receipt: %v", eventType, err)
	}
}

// deliveryReceipts is the comment.delivery and message.delivery events of post, oldest first.
func deliveryReceipts(t *testing.T, database *store.Store, post string) []struct{ Type, Payload string } {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select type, payload::text from events
		where type in ('comment.delivery', 'message.delivery')
		  and coalesce(payload ->> 'comment_id', payload ->> 'message_id') = $1
		order by id
	`, post)
	if err != nil {
		t.Fatalf("read the delivery receipts of %s: %v", post, err)
	}
	receipts, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ Type, Payload string }])
	if err != nil {
		t.Fatalf("read the delivery receipts of %s: %v", post, err)
	}
	return receipts
}

// attemptsJSON is attempts as JSON with each attempt's created_at left out: that is when the
// fixture wrote the attempt, which decides nothing a delete does.
func attemptsJSON(t *testing.T, attempts any) string {
	t.Helper()
	var rows []map[string]json.RawMessage
	if err := json.Unmarshal([]byte(asJSON(t, attempts)), &rows); err != nil {
		t.Fatalf("decode the attempts %T: %v", attempts, err)
	}
	for _, row := range rows {
		delete(row, "created_at")
	}
	return asJSON(t, rows)
}
