package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheSweepLeavesARelease1PostAlone: while this build serves one database beside a later
// release that keeps direct messages as comments, the delivery sweep and a mention's Retry leave
// every row only that release writes as they found it, and a batch of them holds back nothing
// behind it.
//
// The later release's rows are written by SQL, comments_one_owner dropped in the test's own
// database: a batch's worth of direct posts (comments with no issue and no document) to s1, each
// with its mention, its owed attempt - with no claim on every other post and one that lapsed on
// the rest - and its intent, which the undeliverable pass would read as attempts whose document is
// gone; a post it carried from messages into comments (a comment and a message of one id, with no
// comment.created) whose first attempt a later one delivered, which the superseded pass would
// settle; the comment side it mirrored of a message of this build, under a comment.created of
// its own and a message intent of this build, whose mention is gone; and two replies to s1 in the
// carried thread, each a comment and a message of one id with a comment.created of its own, whose
// own attempt 1 is pending under its comment intent and whose message side a Retry of this build
// took up as attempt 2 under its message intent, and that release's mirror of that attempt on the
// comment side, pending under a claim that lapsed. Behind the direct posts in the undeliverable
// pass's order stands an attempt of this build on the issue whose comment no longer holds its
// mention.
//
// After three passes of the sweep, this build's relay of each reply's intents, and then a Retry of
// each reply's mention, one through each version's route, the attempt of this build is settled
// failed with its cause; each reply's own attempt is sent, so the mirror is the one pending attempt
// of its mention when the Retry runs; every other one of the later release's rows reads as it did;
// each Retry answered the attempt it opened beside the mirror's as it answers where no attempt is
// takeable and committed an intent of that attempt alone; the listener was sent each reply once
// under its mention's key and once under its message's, from the relay, and nothing else; and the
// sweep's reads scan none of comments, messages or events whole.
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
	retried := map[string]string{
		"v1": rig.laterMirroredReply(issue, carried, "10 minutes"),
		"v2": rig.laterMirroredReply(issue, carried, "10 minutes"),
	}
	replies := slices.Collect(maps.Values(retried))
	laterPosts := append(slices.Clone(directs), carried)
	laterReleaseReads := slices.Concat(storetest.PostCommentSideReads, storetest.PostMessageSideReads)
	before := storetest.LaterReleaseRows(t, database, laterPosts, laterReleaseReads...)
	mirroredBefore := storetest.LaterReleaseRows(t, database, []string{mirrored}, storetest.PostCommentSideReads...)
	mirroredRetriesBefore := storetest.LaterReleaseRows(t, database, replies, mirroredRetryAttemptsRead)

	for pass := range 3 {
		if err := served.settleOwedDeliveries(ctx); err != nil {
			t.Fatalf("the sweep's pass %d: %v", pass+1, err)
		}
	}
	relaySeededIntents(t, served, database, replies...)
	for _, reply := range replies {
		var attempts string
		if err := database.Pool.QueryRow(ctx, `
			select string_agg(attempt || ' ' || state, ', ' order by attempt) from comment_deliveries where comment_id = $1
		`, reply).Scan(&attempts); err != nil {
			t.Fatalf("read the comment attempts of the reply %s: %v", reply, err)
		}
		if attempts != "1 sent, 2 pending" {
			t.Fatalf("before its Retry the reply %s has comment attempts %s, want 1 sent, 2 pending: "+
				"its own attempt settled by the relay and the mirror the one pending attempt", reply, attempts)
		}
	}
	for _, version := range []string{"v1", "v2"} {
		retry := dispatchRequest(t, handler, http.MethodPost, "/api/"+version+"/comments/"+retried[version]+"/deliveries",
			map[string]any{"delivery": "steer"}, "alice")
		if retry.Code != http.StatusCreated {
			t.Fatalf("the %s Retry of the mirrored reply: status=%d body=%s, want 201", version, retry.Code, retry.Body.String())
		}
		if answered := decodeBody[model.CommentDelivery](t, retry); answered.Attempt != 3 || answered.State != model.DeliveryStatePending {
			t.Errorf("the %s Retry of the mirrored reply answered attempt %d %s, want attempt 3 pending: "+
				"the attempt it opens beside the later release's mirror, attempt 2", version, answered.Attempt, answered.State)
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
	if after := storetest.LaterReleaseRows(t, database, replies, mirroredRetryAttemptsRead); !maps.Equal(after, mirroredRetriesBefore) {
		t.Errorf("a comment Retry took the attempt the later release mirrored of a Retry of this build:\n%s",
			storetest.LaterReleaseDiff(mirroredRetriesBefore, after))
	}
	for version, reply := range retried {
		var intents []string
		for _, intent := range intentsOf(t, database, reply) {
			intents = append(intents, fmt.Sprintf("%s attempt %d %s %s", intent.PostKind, intent.Attempt, intent.DedupeID, intent.State))
		}
		slices.Sort(intents)
		want := []string{
			"comment attempt 1 " + reply + ":session:s1:steer sent",
			"comment attempt 3 " + reply + ":session:s1:steer pending",
			"message attempt 2 " + reply + ":steer sent",
		}
		if !slices.Equal(intents, want) {
			t.Errorf("after the %s Retry the mirrored reply's delivery intents are %q, want %q: the reply's own, "+
				"the Retry's own attempt's and the message intent that names the mirror's", version, intents, want)
		}
	}
	var relayedKeys []string
	for _, reply := range replies {
		relayedKeys = append(relayedKeys, reply+":session:s1:steer", reply+":steer")
	}
	slices.Sort(relayedKeys)
	if keys := keysOf(sends); !slices.Equal(keys, relayedKeys) {
		t.Errorf("the listener was sent %v, want each reply's intents relayed once, %v", keys, relayedKeys)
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

// mirroredRetryAttemptsRead reads, for LaterReleaseRows, the comment attempt 2 of each post $1
// names: the later release's mirror of the Retry of this build that laterMirroredReply writes.
const mirroredRetryAttemptsRead = `select 'mirrored attempts', coalesce(string_agg(to_jsonb(r)::text, E'\n' order by r.comment_id), '')
	from comment_deliveries r where r.comment_id = any($1::uuid[]) and r.attempt = 2`

// laterMirroredReply writes the later release's reply to s1 in thread, a thread on issue: the
// comment and the message of one id, its mention, its comment.created, its attempt 1, pending
// under a claim that lapsed, opened a minute before ago, and that attempt's comment intent, due,
// which this build relays since the reply has its own comment.created; a Retry of this build of
// the reply as a message, by bob - the message's attempt 2, pending under a claim that lapsed,
// opened ago, and its message intent, due; and that release's copy of the Retry's attempt on the
// comment side, every column as the message side holds it. It answers the reply's id.
func (rig sweepRig) laterMirroredReply(issue, thread, ago string) string {
	rig.t.Helper()
	var reply string
	if err := rig.database.Pool.QueryRow(context.Background(), `
		insert into comments (issue_key, author, body, reply_to)
		values ($1, '{"kind":"user","id":"alice"}', '@s1 a reply in the carried thread', $2)
		returning id::text
	`, issue, thread).Scan(&reply); err != nil {
		rig.t.Fatalf("write the reply: %v", err)
	}
	rig.exec(`
		insert into messages (id, issue_key, author, body, target, in_reply_to)
		select id, issue_key, author, body, 'session:s1', $2 from comments where id = $1
	`, reply, thread)
	rig.exec(`
		with mentioned as (insert into comment_mentions (comment_id, target, delivery) values ($1, 'session:s1', 'steer'))
		insert into comment_deliveries (comment_id, target, attempt, delivery, state, claimed_at, created_at)
		values ($1, 'session:s1', 1, 'steer', 'pending', now() - $2::interval - interval '1 minute',
		        now() - $2::interval - interval '1 minute')
	`, reply, ago)
	payload, err := json.Marshal(map[string]any{"id": reply})
	if err != nil {
		rig.t.Fatalf("encode the reply's comment.created: %v", err)
	}
	insertEventRow(rig.t, rig.database, issue, "comment.created", `{"kind":"user","id":"alice"}`, string(payload), time.Now())
	rig.exec(`
		insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq, addressee,
		                              reason, delivery, dedupe_id, claimed_at, created_at)
		select 'comment', d.comment_id, d.target, d.attempt, e.id, 'issue:' || e.issue_key, e.seq, 's1',
		       'mention', d.delivery, d.comment_id::text || ':session:s1:steer', d.claimed_at, d.created_at
		from comment_deliveries d
		join events e on e.issue_key = $2 and e.type = 'comment.created' and e.payload ->> 'id' = d.comment_id::text
		where d.comment_id = $1 and d.attempt = 1
	`, reply, issue)
	rig.exec(`
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, created_at, requested_by)
		values ($1, 2, 'steer', 's1', 'pending', now() - $2::interval, now() - $2::interval, '{"kind":"user","id":"bob"}')
	`, reply, ago)
	rig.exec(`
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
		                              dedupe_id, claimed_at, created_at)
		select 'message', d.message_id, 'session:s1', d.attempt, 'issue:' || $2, 's1', 'direct', d.delivery,
		       d.message_id::text || ':' || d.delivery, d.claimed_at, d.created_at
		from message_deliveries d where d.message_id = $1 and d.attempt = 2
	`, reply, issue)
	rig.exec(`
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at, created_at,
		                                requested_by)
		select message_id, 'session:s1', attempt, delivery, session_id, state, claimed_at, created_at, requested_by
		from message_deliveries where message_id = $1 and attempt = 2
	`, reply)
	return reply
}
