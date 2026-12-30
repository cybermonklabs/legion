//go:build testhooks

package testserver

import (
	"context"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (rig SweepRig) UnpinnedCarriedDirectPost(session, body string) string {
	rig.T.Helper()
	var post string
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		insert into comments (issue_key, artifact_id, author, body) values (null, null, '{"kind":"user","id":"alice"}', $1)
		returning id::text
	`, body).Scan(&post); err != nil {
		rig.T.Fatalf("write the carried direct post: %v", err)
	}
	target := "session:" + session
	rig.Exec(`
		insert into messages (id, issue_key, author, body, target)
		select id, null, author, body, $2 from comments where id = $1
	`, post, target)
	rig.Exec(`insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer')`, post, target)
	rig.Exec(`
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, requested_by)
		values ($1, $2, 1, 'steer', null, 'pending', '{"kind":"user","id":"alice"}')
	`, post, target)
	rig.Exec(`
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
		                              dedupe_id, claimed_at, created_at)
		select 'comment', d.comment_id, d.target, d.attempt, 'agent:' || $2, $2, 'mention', d.delivery,
		       $3, d.claimed_at, d.created_at
		from comment_deliveries d where d.comment_id = $1
	`, post, session, model.MessageIdempotencyKey(post, "steer"))
	rig.MirrorCommentAttempt(post, 1)
	return post
}

func (rig SweepRig) UnpinnedMirroredMessage(issue, target string) string {
	rig.T.Helper()
	_, addressee, _ := strings.Cut(target, ":")
	var message string
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		insert into messages (issue_key, author, body, target)
		values ($1, '{"kind":"user","id":"alice"}', 'A message of this build to ' || $2 || '.', $3)
		returning id::text
	`, issue, addressee, target).Scan(&message); err != nil {
		rig.T.Fatalf("write the message of this build: %v", err)
	}
	rig.Exec(`
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by)
		values ($1, 1, 'steer', '', 'pending', '{"kind":"user","id":"alice"}')
	`, message)
	rig.Exec(`
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
		                              dedupe_id, claimed_at, created_at)
		select 'message', d.message_id, $3, d.attempt, 'issue:' || $2, $4, 'direct', d.delivery,
		       d.message_id::text || ':' || d.delivery, d.claimed_at, d.created_at
		from message_deliveries d where d.message_id = $1
	`, message, issue, target, addressee)
	rig.Exec(`insert into comments (id, issue_key, author, body) select id, issue_key, author, body from messages where id = $1`, message)
	rig.Exec(`insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer')`, message, target)
	rig.Exec(`
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at, created_at, requested_by)
		select message_id, $2, attempt, delivery, nullif(session_id, ''), state, claimed_at, created_at, requested_by
		from message_deliveries where message_id = $1
	`, message, target)
	return message
}
