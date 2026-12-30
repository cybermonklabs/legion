//go:build testhooks

package testserver

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (rig SweepRig) MirroredPendingPair(issue string) string {
	rig.T.Helper()
	var post string
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		insert into messages (issue_key, author, body, target)
		values ($1, '{"kind":"user","id":"alice"}', 'A message of this build to s1, mirrored into comments.', 'session:s1')
		returning id::text
	`, issue).Scan(&post); err != nil {
		rig.T.Fatalf("write the message: %v", err)
	}
	rig.Exec(`
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, created_at, requested_by)
		values ($1, 1, 'steer', 's1', 'pending', now() - interval '5 minutes', now() - interval '5 minutes',
		        '{"kind":"user","id":"alice"}')
	`, post)
	rig.Exec(`
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
		                              dedupe_id, claimed_at, created_at)
		select 'message', d.message_id, 'session:s1', d.attempt, 'issue:' || $2, 's1', 'direct', d.delivery,
		       d.message_id::text || ':' || d.delivery, d.claimed_at, d.created_at
		from message_deliveries d where d.message_id = $1
	`, post, issue)
	rig.Exec(`insert into comments (id, issue_key, author, body) select id, issue_key, author, body from messages where id = $1`, post)
	apitest.InsertEventRow(rig.T, rig.Database, issue, "comment.created", `{"kind":"user","id":"alice"}`, `{"id":"`+post+`"}`, time.Now())
	rig.Exec(`insert into comment_mentions (comment_id, target, delivery) values ($1, 'session:s1', 'steer')`, post)
	rig.MirrorMessageAttempt(post, 1)
	rig.Exec(`
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at, created_at, requested_by)
		values ($1, 'session:s1', 2, 'aside', 's1', 'pending', now() - interval '4 minutes', now() - interval '4 minutes',
		        '{"kind":"user","id":"alice"}')
	`, post)
	rig.Exec(`
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
		                              dedupe_id, claimed_at, created_at)
		select 'comment', d.comment_id, d.target, d.attempt, 'issue:' || $2, 's1', 'mention', d.delivery,
		       $3, d.claimed_at, d.created_at
		from comment_deliveries d where d.comment_id = $1 and d.attempt = 2
	`, post, issue, model.MessageIdempotencyKey(post, "aside"))
	rig.Exec(`
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, created_at, requested_by)
		select comment_id, attempt, delivery, session_id, state, claimed_at, created_at, requested_by
		from comment_deliveries where comment_id = $1 and attempt = 2
	`, post)
	return post
}
