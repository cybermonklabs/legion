//go:build testhooks

package testserver

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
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

func (rig SweepRig) LaterDirectPosts(count int, ago string) []string {
	rig.T.Helper()
	rows, err := rig.Database.Pool.Query(context.Background(), `
		insert into comments (issue_key, artifact_id, author, body)
		select null, null, '{"kind":"user","id":"alice"}', 'A direct post to s1, ' || n from generate_series(1, $1) n
		returning id::text
	`, count)
	if err != nil {
		rig.T.Fatalf("write the direct posts: %v", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		rig.T.Fatalf("write the direct posts: %v", err)
	}
	rig.Exec(`
		insert into comment_mentions (comment_id, target, delivery)
		select id::uuid, 'session:s1', 'steer' from unnest($1::text[]) id
	`, ids)
	rig.Exec(`
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at, created_at)
		select posts.id::uuid, 'session:s1', 1, 'steer', 's1', 'pending',
		       case when posts.n % 2 = 1 then null else now() - $2::interval end, now() - $2::interval
		from unnest($1::text[]) with ordinality as posts(id, n)
	`, ids, ago)
	rig.Exec(`
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
		                              dedupe_id, claimed_at, created_at)
		select 'comment', d.comment_id, d.target, d.attempt, 'agent:s1', 's1', 'mention', 'steer',
		       d.comment_id::text || ':session:s1:steer', d.claimed_at, d.created_at
		from comment_deliveries d where d.comment_id = any($1::uuid[])
	`, ids)
	return ids
}

func (rig SweepRig) LaterCarriedPost(issue, ago string) string {
	rig.T.Helper()
	var post string
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		insert into comments (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', '@s1 a carried message')
		returning id::text
	`, issue).Scan(&post); err != nil {
		rig.T.Fatalf("write the carried post: %v", err)
	}
	rig.Exec(`
		insert into messages (id, issue_key, author, body, target, created_at)
		select id, issue_key, author, body, 'session:s1', now() - $2::interval from comments where id = $1
	`, post, ago)
	rig.Exec(`insert into comment_mentions (comment_id, target, delivery) values ($1, 'session:s1', 'steer')`, post)
	rig.Exec(`
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, envelope_id, claimed_at, created_at, requested_by)
		values ($1, 1, 'steer', 's1', 'pending', null, now() - $2::interval, now() - $2::interval, '{"kind":"user","id":"alice"}'),
		       ($1, 2, 'steer', 's1', 'sent', 'envelope-later', now() - $2::interval + interval '1 minute',
		        now() - $2::interval + interval '1 minute', '{"kind":"user","id":"alice"}')
	`, post, ago)
	rig.Exec(`
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, envelope_id, claimed_at,
		                                created_at, requested_by)
		select message_id, 'session:s1', attempt, delivery, session_id, state, envelope_id, claimed_at, created_at, requested_by
		from message_deliveries where message_id = $1
	`, post)
	return post
}

func (rig SweepRig) LaterMirroredMessage(issue, ago string) string {
	rig.T.Helper()
	var message string
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		insert into messages (issue_key, author, body, target, created_at)
		values ($1, '{"kind":"user","id":"alice"}', 'A message of this build to s1.', 'session:s1', now() - $2::interval)
		returning id::text
	`, issue, ago).Scan(&message); err != nil {
		rig.T.Fatalf("write the message of this build: %v", err)
	}
	rig.Exec(`
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, created_at, requested_by)
		values ($1, 1, 'steer', 's1', 'pending', now() - $2::interval, now() - $2::interval, '{"kind":"user","id":"alice"}')
	`, message, ago)
	rig.Exec(`
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
		                              dedupe_id, claimed_at, created_at)
		select 'message', d.message_id, 'session:s1', d.attempt, 'issue:' || $2, 's1', 'direct', d.delivery,
		       d.message_id::text || ':' || d.delivery, d.claimed_at, d.created_at
		from message_deliveries d where d.message_id = $1
	`, message, issue)
	rig.Exec(`insert into comments (id, issue_key, author, body) select id, issue_key, author, body from messages where id = $1`, message)
	rig.Exec(`
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at, created_at, requested_by)
		select message_id, 'session:s1', attempt, delivery, session_id, state, claimed_at, created_at, requested_by
		from message_deliveries where message_id = $1
	`, message)
	payload, err := json.Marshal(map[string]any{"id": message})
	if err != nil {
		rig.T.Fatalf("encode the mirror's comment.created: %v", err)
	}
	apitest.InsertEventRow(rig.T, rig.Database, issue, "comment.created", `{"kind":"user","id":"alice"}`, string(payload), time.Now())
	return message
}

func (rig SweepRig) LaterRetriedCarriedPost(issue, ago, mode string) string {
	rig.T.Helper()
	var post string
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		insert into comments (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', '@s1 a carried message, retried')
		returning id::text
	`, issue).Scan(&post); err != nil {
		rig.T.Fatalf("write the retried carried post: %v", err)
	}
	rig.Exec(`
		insert into messages (id, issue_key, author, body, target, created_at)
		select id, issue_key, author, body, 'session:s1', now() - $2::interval from comments where id = $1
	`, post, ago)
	rig.Exec(`insert into comment_mentions (comment_id, target, delivery) values ($1, 'session:s1', 'steer')`, post)
	rig.Exec(`
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at, created_at, requested_by)
		values ($1, 'session:s1', 1, $3, 's1', 'pending', now() - $2::interval, now() - $2::interval, '{"kind":"user","id":"alice"}')
	`, post, ago, mode)
	rig.Exec(`
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
		                              dedupe_id, claimed_at, created_at)
		select 'comment', d.comment_id, d.target, d.attempt, 'issue:' || $2, 's1', 'mention', d.delivery,
		       $3, d.claimed_at, d.created_at
		from comment_deliveries d where d.comment_id = $1
	`, post, issue, model.MessageIdempotencyKey(post, mode))
	rig.Exec(`
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, created_at, requested_by)
		select comment_id, attempt, delivery, session_id, state, claimed_at, created_at, requested_by
		from comment_deliveries where comment_id = $1
	`, post)
	return post
}

func (rig SweepRig) LaterMirroredReply(issue, thread, ago string) string {
	rig.T.Helper()
	var reply string
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		insert into comments (issue_key, author, body, reply_to)
		values ($1, '{"kind":"user","id":"alice"}', '@s1 a reply in the carried thread', $2)
		returning id::text
	`, issue, thread).Scan(&reply); err != nil {
		rig.T.Fatalf("write the reply: %v", err)
	}
	rig.Exec(`
		insert into messages (id, issue_key, author, body, target, in_reply_to)
		select id, issue_key, author, body, 'session:s1', $2 from comments where id = $1
	`, reply, thread)
	rig.Exec(`
		with mentioned as (insert into comment_mentions (comment_id, target, delivery) values ($1, 'session:s1', 'steer'))
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at, created_at,
		                                requested_by)
		values ($1, 'session:s1', 1, 'steer', 's1', 'pending', now() - $2::interval, now() - $2::interval,
		        '{"kind":"user","id":"alice"}')
	`, reply, ago)
	payload, err := json.Marshal(map[string]any{"id": reply})
	if err != nil {
		rig.T.Fatalf("encode the reply's comment.created: %v", err)
	}
	apitest.InsertEventRow(rig.T, rig.Database, issue, "comment.created", `{"kind":"user","id":"alice"}`, string(payload), time.Now())
	rig.Exec(`
		insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq, addressee,
		                              reason, delivery, dedupe_id, claimed_at, created_at)
		select 'comment', d.comment_id, d.target, d.attempt, e.id, 'issue:' || e.issue_key, e.seq, 's1',
		       'mention', d.delivery, $3, d.claimed_at, d.created_at
		from comment_deliveries d
		join events e on e.issue_key = $2 and e.type = 'comment.created' and e.payload ->> 'id' = d.comment_id::text
		where d.comment_id = $1 and d.attempt = 1
	`, reply, issue, model.MessageIdempotencyKey(reply, "steer"))
	return reply
}

func (rig SweepRig) MirrorCommentAttempt(post string, attempt int) {
	rig.T.Helper()
	rig.Exec(`
		insert into message_deliveries (message_id, attempt, delivery, session_id, envelope_id, state, claimed_at, created_at,
		                                requested_by)
		select comment_id, attempt, delivery, coalesce(session_id, ''), envelope_id, state, claimed_at, created_at, requested_by
		from comment_deliveries where comment_id = $1 and attempt = $2
	`, post, attempt)
}

func (rig SweepRig) LapseAttemptClaims(post string, attempt int) {
	rig.T.Helper()
	rig.Exec(`
		with lapsed as (select now() - interval '10 minutes' as at),
		message_side as (
			update message_deliveries set claimed_at = (select at from lapsed) where message_id = $1 and attempt = $2
		),
		comment_side as (
			update comment_deliveries set claimed_at = (select at from lapsed) where comment_id = $1 and attempt = $2
		)
		update delivery_intents set claimed_at = (select at from lapsed)
		where post_id = $1 and attempt = $2 and state = 'pending'
	`, post, attempt)
}

func (rig SweepRig) MirrorMessageAttempt(post string, attempt int) {
	rig.T.Helper()
	rig.Exec(`
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at, created_at,
		                                requested_by)
		select message_id, 'session:s1', attempt, delivery, session_id, state, claimed_at, created_at, requested_by
		from message_deliveries where message_id = $1 and attempt = $2
	`, post, attempt)
}

func (rig SweepRig) SupersededAttempt(issue string) string {
	rig.T.Helper()
	var comment string
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		insert into comments (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', '@s1 a comment of this build')
		returning id::text
	`, issue).Scan(&comment); err != nil {
		rig.T.Fatalf("write the comment of this build: %v", err)
	}
	rig.Exec(`insert into comment_mentions (comment_id, target, delivery) values ($1, 'session:s1', 'steer')`, comment)
	rig.Exec(`
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, envelope_id, claimed_at,
		                                created_at, requested_by)
		values ($1, 'session:s1', 1, 'steer', 's1', 'pending', null, null, now() - interval '12 minutes',
		        '{"kind":"user","id":"alice"}'),
		       ($1, 'session:s1', 2, 'steer', 's1', 'sent', 'envelope-later', now() - interval '11 minutes',
		        now() - interval '11 minutes', '{"kind":"user","id":"alice"}')
	`, comment)
	return comment
}

func (rig SweepRig) NameAttemptByMessageIntent(issue, post string, attempt int) {
	rig.T.Helper()
	rig.Exec(`
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
		                              dedupe_id, claimed_at, created_at)
		values ('message', $1::uuid, 'session:s1', $2, 'issue:' || $3, 's1', 'direct', 'steer', $1::uuid::text || ':steer',
		        now(), now())
	`, post, attempt, issue)
}
