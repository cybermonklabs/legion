package api

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheSweepLeavesARelease1PostAlone: while this build serves one database beside a later
// release that keeps direct messages as comments, the delivery sweep leaves every row only that
// release writes as it found it, and a batch of them holds back nothing behind it.
//
// The later release's rows are written by SQL, comments_one_owner dropped in the test's own
// database: a batch's worth of direct posts (comments with no issue and no document) to s1, each
// with its mention, its owed attempt - with no claim on every other post and one that lapsed on
// the rest - and its intent, which the undeliverable pass would read as attempts whose document is
// gone; a post it carried from messages into comments (a comment and a message of one id, with no
// comment.created) whose first attempt a later one delivered, which the superseded pass would
// settle; and the comment side it mirrored of a message of this build, under a comment.created of
// its own and a message intent of this build, whose mention is gone. Behind the direct posts in the
// undeliverable pass's order stands an attempt of this build on the issue whose comment no longer
// holds its mention.
//
// After three passes of the sweep, the attempt of this build is settled failed with its cause, every
// one of the later release's rows reads as it did, the listener was sent nothing, and the sweep's
// reads scan none of comments, messages or events whole.
func TestTheSweepLeavesARelease1PostAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	listener, sends := newBroadcastListener(t, agentSessions)
	statements := &storetest.StatementArgsRecorder{}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
		envoyURL: listener.URL, clock: clocktest.Held(), tracer: statements,
	})
	served.sweepBatch = 2
	rig := sweepRig{t: t, database: database}
	issue := createTestIssue(t, handler, "LATER", "Beside a later release")
	rig.exec(`alter table comments drop constraint comments_one_owner`)

	directs := rig.laterDirectPosts(served.sweepBatchSize(), "10 minutes")
	carried := rig.laterCarriedPost(issue, "12 minutes")
	gone := rig.strandMentions(issue, 1, "9 minutes", false)[0]
	mirrored := rig.laterMirroredMessage(issue, "8 minutes")
	laterPosts := append(slices.Clone(directs), carried)
	laterReleaseReads := slices.Concat(storetest.PostCommentSideReads, storetest.PostMessageSideReads)
	before := storetest.LaterReleaseRows(t, database, laterPosts, laterReleaseReads...)
	mirroredBefore := storetest.LaterReleaseRows(t, database, []string{mirrored}, storetest.PostCommentSideReads...)

	for pass := range 3 {
		if err := served.settleOwedDeliveries(ctx); err != nil {
			t.Fatalf("the sweep's pass %d: %v", pass+1, err)
		}
	}

	var state string
	var failure *string
	if err := database.Pool.QueryRow(ctx, `
		select state, error from comment_deliveries where comment_id = $1 and attempt = 1
	`, gone).Scan(&state, &failure); err != nil {
		t.Fatalf("read the attempt of this build whose mention is gone: %v", err)
	}
	if state != "failed" || failure == nil || *failure != undeliverableMentionGone {
		t.Errorf("the attempt of this build behind the direct posts reads %s with error %v, want failed with %q: "+
			"a batch of the later release's attempts held it back", state, failure, undeliverableMentionGone)
	}
	if after := storetest.LaterReleaseRows(t, database, laterPosts, laterReleaseReads...); !maps.Equal(after, before) {
		t.Errorf("the later release's rows changed:\n%s", storetest.LaterReleaseDiff(before, after))
	}
	if after := storetest.LaterReleaseRows(t, database, []string{mirrored}, storetest.PostCommentSideReads...); !maps.Equal(after, mirroredBefore) {
		t.Errorf("the comment side the later release mirrored of this build's message changed:\n%s",
			storetest.LaterReleaseDiff(mirroredBefore, after))
	}
	if keys := keysOf(sends); len(keys) > 0 {
		t.Errorf("the sweep sent %v, want nothing", keys)
	}

	reads := statements.Matching("from comment_deliveries d", "order by d.created_at")
	if len(reads) < 2 {
		t.Fatalf("the sweep ran %d reads of comment_deliveries, want the undeliverable pass's and the superseded pass's", len(reads))
	}
	for _, read := range reads {
		storetest.RequireNoScanOfPosts(t, "the sweep's read", planWithoutSeqScans(t, database, read.SQL, read.Args...), read.SQL)
	}
}

// laterDirectPosts writes count direct posts to s1 as the later release writes them: each a
// comment with no issue and no document, its mention, its attempt pending, opened ago, with no
// claim on every other post and one as old as the attempt, lapsed, on the rest, and its intent of
// the same claim. It answers the posts' ids.
func (rig sweepRig) laterDirectPosts(count int, ago string) []string {
	rig.t.Helper()
	rows, err := rig.database.Pool.Query(context.Background(), `
		insert into comments (issue_key, artifact_id, author, body)
		select null, null, '{"kind":"user","id":"alice"}', 'A direct post to s1, ' || n from generate_series(1, $1) n
		returning id::text
	`, count)
	if err != nil {
		rig.t.Fatalf("write the direct posts: %v", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		rig.t.Fatalf("write the direct posts: %v", err)
	}
	rig.exec(`
		insert into comment_mentions (comment_id, target, delivery)
		select id::uuid, 'session:s1', 'steer' from unnest($1::text[]) id
	`, ids)
	rig.exec(`
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at, created_at)
		select posts.id::uuid, 'session:s1', 1, 'steer', 's1', 'pending',
		       case when posts.n % 2 = 1 then null else now() - $2::interval end, now() - $2::interval
		from unnest($1::text[]) with ordinality as posts(id, n)
	`, ids, ago)
	rig.exec(`
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
		                              dedupe_id, claimed_at, created_at)
		select 'comment', d.comment_id, d.target, d.attempt, 'agent:s1', 's1', 'mention', 'steer',
		       d.comment_id::text || ':session:s1:steer', d.claimed_at, d.created_at
		from comment_deliveries d where d.comment_id = any($1::uuid[])
	`, ids)
	return ids
}

// laterCarriedPost writes a post the later release carried from messages into comments on issue,
// to s1: the comment and the message of one id, with no comment.created, its mention, and the
// message's two attempts with their copies on the comment side - the first pending under a claim
// that lapsed, opened ago, the second sent a minute later. It answers the post's id.
func (rig sweepRig) laterCarriedPost(issue, ago string) string {
	rig.t.Helper()
	var post string
	if err := rig.database.Pool.QueryRow(context.Background(), `
		insert into comments (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', '@s1 a carried message')
		returning id::text
	`, issue).Scan(&post); err != nil {
		rig.t.Fatalf("write the carried post: %v", err)
	}
	rig.exec(`
		insert into messages (id, issue_key, author, body, target, created_at)
		select id, issue_key, author, body, 'session:s1', now() - $2::interval from comments where id = $1
	`, post, ago)
	rig.exec(`insert into comment_mentions (comment_id, target, delivery) values ($1, 'session:s1', 'steer')`, post)
	rig.exec(`
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, envelope_id, claimed_at, created_at, requested_by)
		values ($1, 1, 'steer', 's1', 'pending', null, now() - $2::interval, now() - $2::interval, '{"kind":"user","id":"alice"}'),
		       ($1, 2, 'steer', 's1', 'sent', 'envelope-later', now() - $2::interval + interval '1 minute',
		        now() - $2::interval + interval '1 minute', '{"kind":"user","id":"alice"}')
	`, post, ago)
	rig.exec(`
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, envelope_id, claimed_at,
		                                created_at, requested_by)
		select message_id, 'session:s1', attempt, delivery, session_id, state, envelope_id, claimed_at, created_at, requested_by
		from message_deliveries where message_id = $1
	`, post)
	return post
}

// laterMirroredMessage writes a message of this build to s1 on issue, its attempt pending under its
// intent's claim, opened ago, and the later release's mirror of it: the comment of the same id,
// whose mention is gone, the comment side's copy of the attempt, and a comment.created of the copy.
// It answers the message's id.
func (rig sweepRig) laterMirroredMessage(issue, ago string) string {
	rig.t.Helper()
	var message string
	if err := rig.database.Pool.QueryRow(context.Background(), `
		insert into messages (issue_key, author, body, target, created_at)
		values ($1, '{"kind":"user","id":"alice"}', 'A message of this build to s1.', 'session:s1', now() - $2::interval)
		returning id::text
	`, issue, ago).Scan(&message); err != nil {
		rig.t.Fatalf("write the message of this build: %v", err)
	}
	rig.exec(`
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, created_at, requested_by)
		values ($1, 1, 'steer', 's1', 'pending', now() - $2::interval, now() - $2::interval, '{"kind":"user","id":"alice"}')
	`, message, ago)
	rig.exec(`
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
		                              dedupe_id, claimed_at, created_at)
		select 'message', d.message_id, 'session:s1', d.attempt, 'issue:' || $2, 's1', 'direct', d.delivery,
		       d.message_id::text || ':' || d.delivery, d.claimed_at, d.created_at
		from message_deliveries d where d.message_id = $1
	`, message, issue)
	rig.exec(`insert into comments (id, issue_key, author, body) select id, issue_key, author, body from messages where id = $1`, message)
	rig.exec(`
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at, created_at, requested_by)
		select message_id, 'session:s1', attempt, delivery, session_id, state, claimed_at, created_at, requested_by
		from message_deliveries where message_id = $1
	`, message)
	payload, err := json.Marshal(map[string]any{"id": message})
	if err != nil {
		rig.t.Fatalf("encode the mirror's comment.created: %v", err)
	}
	insertEventRow(rig.t, rig.database, issue, "comment.created", `{"kind":"user","id":"alice"}`, string(payload), time.Now())
	return message
}
