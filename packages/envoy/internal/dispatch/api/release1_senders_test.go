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
// release that keeps direct messages as comments, the delivery sweep and the Retries of a comment
// and of a message leave every row only that release writes as they found it, and a batch of them
// holds back nothing behind it.
//
// The later release's rows are written by SQL, comments_one_owner dropped in the test's own
// database: a batch's worth of direct posts (comments with no issue and no document) to s1, each
// with its mention, its owed attempt - with no claim on every other post and one that lapsed on
// the rest - and its intent, which the undeliverable pass would read as attempts whose document is
// gone; a post it carried from messages into comments (a comment and a message of one id, with no
// comment.created) whose first attempt a later one delivered, which the superseded pass would
// settle; the comment side it mirrored of a message of this build, under a comment.created of
// its own and a message intent of this build, whose mention is gone; and six replies to s1 in the
// carried thread, each a comment and a message of one id with a comment.created of its own, its
// mention in steer and its attempt 1 sent on both sides. On five of them a message Retry of this
// build in aside, through its route, opens message attempt 2 under a message intent of its own,
// and that release mirrors the attempt on the comment side. Behind the direct posts in the
// undeliverable pass's order stands an attempt of this build on the issue whose comment no longer
// holds its mention.
//
// After three passes of the sweep, comment Retries of each reply's mention run: in aside, the
// mirror's own mode, through each version's route; in steer, the mention's mode and another than
// the mirror's, through each; on the fifth reply one in steer and then one in aside; and on the
// reply with no mirror, one in aside. Then this build's relay sends what is due. The attempt of
// this build is settled failed with its cause, and every one of the later release's rows reads as
// it did. A Retry in the mirror's own mode opens no attempt, commits no intent and answers the
// mirror as it stands, which this build's message relay sends under its message intent's key, also
// behind an attempt an earlier Retry opened and still holds; a Retry in another mode, and one with
// no attempt pending, answers the attempt it opened, as it answers where no attempt is takeable,
// and committed an intent of that attempt alone. A message Retry, through each version's route, of
// a post the later release carried whose one pending message attempt is that release's copy of the
// attempt its Retry took up under a comment intent opens nothing in either mode, answers that
// attempt as it stands and leaves it as it was with no receipt; one of a post that release carried
// to a role with no issue and no document opens nothing in either mode and answers that release's
// queued attempt as it stands. The listener was sent each mirrored reply once under its message
// intent's key, and each attempt a Retry opened once under its mention's key, from the relay, and
// nothing else; and the sweep's reads scan none of comments, messages or events whole.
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
	// Each reply's Retries, in the order they run, and whether the later release mirrored a Retry
	// of this build of the reply as a message. The mirror is in aside, a mode other than the
	// mention's own steer, so a Retry is held to the mirror's mode, not the mention's.
	const mirrorMode = "aside"
	type mentionRetry struct{ version, mode string }
	cases := []struct {
		mirrored bool
		retries  []mentionRetry
	}{
		{true, []mentionRetry{{"v1", mirrorMode}}},
		{true, []mentionRetry{{"v2", mirrorMode}}},
		{true, []mentionRetry{{"v1", "steer"}}},
		{true, []mentionRetry{{"v2", "steer"}}},
		{true, []mentionRetry{{"v2", "steer"}, {"v1", mirrorMode}}},
		{false, []mentionRetry{{"v1", mirrorMode}}},
	}
	// Each mirrored reply's message side takes a Retry of this build in aside through the route, which
	// opens message attempt 2 under its own message intent, as no attempt of the reply is pending,
	// and the later release mirrors that attempt on the comment side.
	replies := make([]string, len(cases))
	var mirroredReplies []string
	for index, retried := range cases {
		replies[index] = rig.laterMirroredReply(issue, carried, "10 minutes")
		if !retried.mirrored {
			continue
		}
		retry := dispatchRequest(t, handler, http.MethodPost, "/api/v1/messages/"+replies[index]+"/deliveries",
			map[string]any{"delivery": mirrorMode}, "alice")
		if answered := decodeBody[model.MessageDelivery](t, retry); retry.Code != http.StatusCreated || answered.Attempt != 2 {
			t.Fatalf("the message Retry in %s of the reply %s: status=%d body=%s, want 201 with attempt 2",
				mirrorMode, replies[index], retry.Code, retry.Body.String())
		}
		rig.mirrorMessageAttempt(replies[index], 2)
		mirroredReplies = append(mirroredReplies, replies[index])
	}
	laterPosts := append(slices.Clone(directs), carried)
	laterReleaseReads := slices.Concat(storetest.PostCommentSideReads, storetest.PostMessageSideReads)
	before := storetest.LaterReleaseRows(t, database, laterPosts, laterReleaseReads...)
	mirroredBefore := storetest.LaterReleaseRows(t, database, []string{mirrored}, storetest.PostCommentSideReads...)
	mirroredRetriesBefore := storetest.LaterReleaseRows(t, database, mirroredReplies, mirroredRetryAttemptsRead)

	for pass := range 3 {
		if err := served.settleOwedDeliveries(ctx); err != nil {
			t.Fatalf("the sweep's pass %d: %v", pass+1, err)
		}
	}
	for index, reply := range replies {
		var attempts string
		if err := database.Pool.QueryRow(ctx, `
			select string_agg(attempt || ' ' || state, ', ' order by attempt) from comment_deliveries where comment_id = $1
		`, reply).Scan(&attempts); err != nil {
			t.Fatalf("read the comment attempts of the reply %s: %v", reply, err)
		}
		if want := map[bool]string{true: "1 sent, 2 pending", false: "1 sent"}[cases[index].mirrored]; attempts != want {
			t.Fatalf("before its Retry the reply %s has comment attempts %s, want %s: its own attempt sent and, where "+
				"mirrored, the mirror the one pending attempt", reply, attempts, want)
		}
	}
	// opened is the attempt the Retries of each reply opened, 0 for none.
	opened := make([]int, len(replies))
	for index, retried := range cases {
		for _, retry := range retried.retries {
			answer := dispatchRequest(t, handler, http.MethodPost, "/api/"+retry.version+"/comments/"+replies[index]+"/deliveries",
				map[string]any{"delivery": retry.mode}, "alice")
			if answer.Code != http.StatusCreated {
				t.Fatalf("the %s Retry in %s of the reply: status=%d body=%s, want 201",
					retry.version, retry.mode, answer.Code, answer.Body.String())
			}
			want, why := 2, "the later release's mirror as it stands, which the message relay sends under its message intent's key"
			switch {
			case !retried.mirrored:
				want, why = 2, "the attempt it opens where no attempt is pending"
				opened[index] = want
			case retry.mode != mirrorMode:
				want, why = 3, "the attempt it opens beside the later release's mirror, attempt 2, in another mode"
				opened[index] = want
			}
			if answered := decodeBody[model.CommentDelivery](t, answer); answered.Attempt != want || answered.State != model.DeliveryStatePending {
				t.Errorf("the %s Retry in %s of the reply answered attempt %d %s, want attempt %d pending: %s",
					retry.version, retry.mode, answered.Attempt, answered.State, want, why)
			}
		}
	}
	relaySeededIntents(t, served, database, replies...)
	// A message Retry, through each version's route, of a post the later release carried, whose one
	// pending attempt on the message side is that release's copy of the attempt its Retry took up
	// under a comment intent, in that attempt's own mode and in another, the mention's own steer:
	// each opens nothing and answers that attempt as it stands, whose mode only that release changes.
	messageRetries := []mentionRetry{{"v1", mirrorMode}, {"v2", mirrorMode}, {"v1", "steer"}, {"v2", "steer"}}
	retriedPosts := make([]string, len(messageRetries))
	for index := range messageRetries {
		retriedPosts[index] = rig.laterRetriedCarriedPost(issue, "10 minutes", mirrorMode)
	}
	retriedPostsBefore := storetest.LaterReleaseRows(t, database, retriedPosts, laterMessageAttemptsRead)
	for index, retry := range messageRetries {
		post := retriedPosts[index]
		answer := dispatchRequest(t, handler, http.MethodPost, "/api/"+retry.version+"/messages/"+post+"/deliveries",
			map[string]any{"delivery": retry.mode}, "alice")
		if answer.Code != http.StatusCreated {
			t.Fatalf("the %s message Retry in %s of the carried post: status=%d body=%s, want 201",
				retry.version, retry.mode, answer.Code, answer.Body.String())
		}
		if answered := decodeBody[model.MessageDelivery](t, answer); answered.Attempt != 1 || answered.State != model.DeliveryStatePending {
			t.Errorf("the %s message Retry in %s of the carried post answered attempt %d %s, want attempt 1 pending: "+
				"the later release's attempt as it stands", retry.version, retry.mode, answered.Attempt, answered.State)
		}
		var attempts string
		if err := database.Pool.QueryRow(ctx, `
			select string_agg(attempt || ' ' || state, ', ' order by attempt) from message_deliveries where message_id = $1
		`, post).Scan(&attempts); err != nil {
			t.Fatalf("read the message attempts of the carried post %s: %v", post, err)
		}
		var intents []string
		for _, intent := range intentsOf(t, database, post) {
			if intent.PostKind != model.IntentPostComment {
				intents = append(intents, fmt.Sprintf("%s attempt %d", intent.PostKind, intent.Attempt))
			}
		}
		if attempts != "1 pending" || len(intents) != 0 {
			t.Errorf("after the %s message Retry in %s the carried post has message attempts %s and message intents %q, "+
				"want 1 pending and none", retry.version, retry.mode, attempts, intents)
		}
	}
	if after := storetest.LaterReleaseRows(t, database, retriedPosts, laterMessageAttemptsRead); !maps.Equal(after, retriedPostsBefore) {
		t.Errorf("a message Retry changed the later release's attempt of a post it carried:\n%s",
			storetest.LaterReleaseDiff(retriedPostsBefore, after))
	}
	var receipts int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from events where type = 'message.delivery' and payload ->> 'message_id' = any($1::text[])
	`, retriedPosts).Scan(&receipts); err != nil {
		t.Fatalf("count the message receipts of the carried posts: %v", err)
	}
	if receipts != 0 {
		t.Errorf("the message Retries appended %d message.delivery receipts for the carried posts, want none", receipts)
	}
	// A delete of a post the later release carried, as a comment and as a message, settles neither
	// side's pending attempt of that release, which that release settles, and appends no receipt
	// for it.
	deletedPosts := map[string]string{
		"/api/v1/comments/": rig.laterRetriedCarriedPost(issue, "10 minutes", mirrorMode),
		"/api/v1/messages/": rig.laterRetriedCarriedPost(issue, "10 minutes", mirrorMode),
	}
	deletedAttemptsRead := `select 'attempts of deleted posts', coalesce(string_agg(row::text, E'\n' order by row::text), '') from (
		select to_jsonb(c) - 'claimed_at' as row from comment_deliveries c where c.comment_id = any($1::uuid[])
		union all
		select to_jsonb(m) - 'claimed_at' from message_deliveries m where m.message_id = any($1::uuid[])) attempts`
	deletedBefore := storetest.LaterReleaseRows(t, database, slices.Collect(maps.Values(deletedPosts)), deletedAttemptsRead)
	for route, post := range deletedPosts {
		if deleted := dispatchRequest(t, handler, http.MethodDelete, route+post, nil, "alice"); deleted.Code != http.StatusOK {
			t.Fatalf("DELETE %s%s of a post the later release carried: status=%d body=%s, want 200", route, post, deleted.Code, deleted.Body.String())
		}
	}
	if after := storetest.LaterReleaseRows(t, database, slices.Collect(maps.Values(deletedPosts)), deletedAttemptsRead); !maps.Equal(after, deletedBefore) {
		t.Errorf("a delete settled the later release's attempt of a post it carried:\n%s", storetest.LaterReleaseDiff(deletedBefore, after))
	}
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from events
		where type in ('comment.delivery', 'message.delivery')
		  and coalesce(payload ->> 'comment_id', payload ->> 'message_id') = any($1::text[])
	`, slices.Collect(maps.Values(deletedPosts))).Scan(&receipts); err != nil {
		t.Fatalf("count the delivery receipts of the deleted posts: %v", err)
	}
	if receipts != 0 {
		t.Errorf("the deletes appended %d delivery receipts for the later release's attempts, want none", receipts)
	}
	// A message Retry, through each version's route and in either mode, of a post the later release
	// carried to a role with no issue and no document opens nothing and answers that release's
	// attempt as it stands, so no attempt of this build of such a post is sent or kept.
	rolePosts := map[mentionRetry]string{}
	for _, retry := range []mentionRetry{{"v1", mirrorMode}, {"v2", mirrorMode}, {"v1", "steer"}, {"v2", "steer"}} {
		rolePosts[retry] = rig.laterRoleCarriedPost(mirrorMode)
	}
	roleAttemptsBefore := storetest.LaterReleaseRows(t, database, slices.Collect(maps.Values(rolePosts)), laterRoleAttemptsRead)
	for retry, post := range rolePosts {
		answer := dispatchRequest(t, handler, http.MethodPost, "/api/"+retry.version+"/messages/"+post+"/deliveries",
			map[string]any{"delivery": retry.mode}, "alice")
		if answer.Code != http.StatusCreated {
			t.Fatalf("the %s message Retry in %s of the carried role post: status=%d body=%s, want 201",
				retry.version, retry.mode, answer.Code, answer.Body.String())
		}
		if answered := decodeBody[model.MessageDelivery](t, answer); answered.Attempt != 1 || answered.State != model.DeliveryStateQueued {
			t.Errorf("the %s message Retry in %s of the carried role post answered attempt %d %s, want attempt 1 queued: "+
				"the later release's attempt as it stands", retry.version, retry.mode, answered.Attempt, answered.State)
		}
		var intents []string
		for _, intent := range intentsOf(t, database, post) {
			intents = append(intents, fmt.Sprintf("%s attempt %d", intent.PostKind, intent.Attempt))
		}
		if len(intents) != 0 {
			t.Errorf("the %s message Retry in %s of the carried role post committed the intents %q, want none",
				retry.version, retry.mode, intents)
		}
	}
	if after := storetest.LaterReleaseRows(t, database, slices.Collect(maps.Values(rolePosts)), laterRoleAttemptsRead); !maps.Equal(after, roleAttemptsBefore) {
		t.Errorf("a message Retry of a carried role post opened or changed an attempt:\n%s",
			storetest.LaterReleaseDiff(roleAttemptsBefore, after))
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
	if after := storetest.LaterReleaseRows(t, database, mirroredReplies, mirroredRetryAttemptsRead); !maps.Equal(after, mirroredRetriesBefore) {
		t.Errorf("a comment Retry took the attempt the later release mirrored of a Retry of this build:\n%s",
			storetest.LaterReleaseDiff(mirroredRetriesBefore, after))
	}
	for index, reply := range replies {
		var attempts string
		if err := database.Pool.QueryRow(ctx, `
			select string_agg(attempt || ' ' || state, ', ' order by attempt) from comment_deliveries where comment_id = $1
		`, reply).Scan(&attempts); err != nil {
			t.Fatalf("read the comment attempts of the reply %s: %v", reply, err)
		}
		var intents []string
		for _, intent := range intentsOf(t, database, reply) {
			intents = append(intents, fmt.Sprintf("%s attempt %d %s %s", intent.PostKind, intent.Attempt, intent.DedupeID, intent.State))
		}
		slices.Sort(intents)
		wantAttempts := "1 sent"
		wantIntents := []string{"comment attempt 1 " + reply + ":session:s1:steer sent"}
		if cases[index].mirrored {
			wantAttempts += ", 2 pending"
			wantIntents = append(wantIntents, "message attempt 2 "+reply+":"+mirrorMode+" sent")
		}
		if opened[index] != 0 {
			wantAttempts += fmt.Sprintf(", %d sent", opened[index])
			wantIntents = append(wantIntents, fmt.Sprintf("comment attempt %d %s:session:s1:steer sent", opened[index], reply))
		}
		slices.Sort(wantIntents)
		if attempts != wantAttempts {
			t.Errorf("after the Retries %v and the relay the reply has comment attempts %s, want %s", cases[index].retries, attempts, wantAttempts)
		}
		if !slices.Equal(intents, wantIntents) {
			t.Errorf("after the Retries %v and the relay the reply's delivery intents are %q, want %q: the reply's own, "+
				"the message intent that names the mirror's, and the Retry's own attempt's where it opened one",
				cases[index].retries, intents, wantIntents)
		}
	}
	var relayedKeys []string
	for index, reply := range replies {
		if cases[index].mirrored {
			relayedKeys = append(relayedKeys, reply+":"+mirrorMode)
		}
		if opened[index] != 0 {
			relayedKeys = append(relayedKeys, reply+":session:s1:steer")
		}
	}
	slices.Sort(relayedKeys)
	if keys := keysOf(sends); !slices.Equal(keys, relayedKeys) {
		t.Errorf("the listener was sent %v, want each reply's due intents relayed once, %v", keys, relayedKeys)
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

// laterMessageAttemptsRead reads, for LaterReleaseRows, the message attempt 1 of each post $1
// names: the later release's copy of the attempt its Retry took up, which laterRetriedCarriedPost
// writes.
const laterMessageAttemptsRead = `select 'later message attempts', coalesce(string_agg(to_jsonb(r)::text, E'\n' order by r.message_id), '')
	from message_deliveries r where r.message_id = any($1::uuid[]) and r.attempt = 1`

// laterRoleAttemptsRead reads, for LaterReleaseRows, every message attempt of each post $1 names:
// the later release's attempt of a post to a role that laterRoleCarriedPost writes, and any a
// Retry opened beside it.
const laterRoleAttemptsRead = `select 'later role attempts', coalesce(string_agg(to_jsonb(r)::text, E'\n' order by r.message_id, r.attempt), '')
	from message_deliveries r where r.message_id = any($1::uuid[])`

// laterRoleCarriedPost writes a post the later release carried from messages into comments to the
// role later-role with no issue and no document, as that release keeps a message with no issue to a
// role until an attempt reaches a session: the comment and the message of one id, with no
// comment.created, its mention of the role, and attempt 1 on both sides in mode, queued with no
// session pinned under the envelope of the copy the listener keeps for the role. It answers the
// post's id.
func (rig sweepRig) laterRoleCarriedPost(mode string) string {
	rig.t.Helper()
	var post string
	if err := rig.database.Pool.QueryRow(context.Background(), `
		insert into comments (author, body) values ('{"kind":"user","id":"alice"}', 'A message to the role, carried into comments.')
		returning id::text
	`).Scan(&post); err != nil {
		rig.t.Fatalf("write the carried role post: %v", err)
	}
	rig.exec(`insert into messages (id, author, body, target) select id, author, body, 'role:later-role' from comments where id = $1`, post)
	rig.exec(`insert into comment_mentions (comment_id, target, delivery) values ($1, 'role:later-role', $2)`, post, mode)
	rig.exec(`
		insert into comment_deliveries (comment_id, target, attempt, delivery, envelope_id, state)
		values ($1, 'role:later-role', 1, $2, $3, 'queued')
	`, post, mode, "envelope-"+post)
	rig.exec(`
		insert into message_deliveries (message_id, attempt, delivery, session_id, envelope_id, state, requested_by)
		values ($1, 1, $2, '', $3, 'queued', '{"kind":"user","id":"alice"}')
	`, post, mode, "envelope-"+post)
	return post
}

// laterRetriedCarriedPost writes a post the later release carried from messages into comments on
// issue, to s1, whose Retry that release took up in mode: the comment and the message of one id,
// with no comment.created, its mention in steer, the Retry's attempt 1 on the comment side,
// pinned to s1 and pending under a claim that lapsed, opened ago, with its comment intent, and
// that release's copy of the attempt on the message side. It answers the post's id.
func (rig sweepRig) laterRetriedCarriedPost(issue, ago, mode string) string {
	rig.t.Helper()
	var post string
	if err := rig.database.Pool.QueryRow(context.Background(), `
		insert into comments (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', '@s1 a carried message, retried')
		returning id::text
	`, issue).Scan(&post); err != nil {
		rig.t.Fatalf("write the retried carried post: %v", err)
	}
	rig.exec(`
		insert into messages (id, issue_key, author, body, target, created_at)
		select id, issue_key, author, body, 'session:s1', now() - $2::interval from comments where id = $1
	`, post, ago)
	rig.exec(`insert into comment_mentions (comment_id, target, delivery) values ($1, 'session:s1', 'steer')`, post)
	rig.exec(`
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at, created_at, requested_by)
		values ($1, 'session:s1', 1, $3, 's1', 'pending', now() - $2::interval, now() - $2::interval, '{"kind":"user","id":"alice"}')
	`, post, ago, mode)
	rig.exec(`
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
		                              dedupe_id, claimed_at, created_at)
		select 'comment', d.comment_id, d.target, d.attempt, 'issue:' || $2, 's1', 'mention', d.delivery,
		       d.comment_id::text || ':session:s1:steer', d.claimed_at, d.created_at
		from comment_deliveries d where d.comment_id = $1
	`, post, issue)
	rig.exec(`
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, created_at, requested_by)
		select comment_id, attempt, delivery, session_id, state, claimed_at, created_at, requested_by
		from comment_deliveries where comment_id = $1
	`, post)
	return post
}

// laterMirroredReply writes the later release's reply to s1 in thread, a thread on issue: the
// comment and the message of one id, its mention in steer, its comment.created, and its attempt 1,
// opened a minute before ago and sent under that attempt's comment intent, settled, with that
// release's copy of the attempt on the message side. It answers the reply's id.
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
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, envelope_id, state, claimed_at,
		                                created_at, requested_by)
		values ($1, 'session:s1', 1, 'steer', 's1', $3, 'sent', now() - $2::interval - interval '1 minute',
		        now() - $2::interval - interval '1 minute', '{"kind":"user","id":"alice"}')
	`, reply, ago, "envelope-"+reply)
	rig.exec(`
		insert into message_deliveries (message_id, attempt, delivery, session_id, envelope_id, state, claimed_at, created_at,
		                                requested_by)
		select comment_id, attempt, delivery, session_id, envelope_id, state, claimed_at, created_at, requested_by
		from comment_deliveries where comment_id = $1 and attempt = 1
	`, reply)
	payload, err := json.Marshal(map[string]any{"id": reply})
	if err != nil {
		rig.t.Fatalf("encode the reply's comment.created: %v", err)
	}
	insertEventRow(rig.t, rig.database, issue, "comment.created", `{"kind":"user","id":"alice"}`, string(payload), time.Now())
	rig.exec(`
		insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq, addressee,
		                              reason, delivery, dedupe_id, state, attempt_count, claimed_at, first_tried_at,
		                              created_at, settled_at)
		select 'comment', d.comment_id, d.target, d.attempt, e.id, 'issue:' || e.issue_key, e.seq, 's1',
		       'mention', d.delivery, d.comment_id::text || ':session:s1:steer', 'sent', 1, d.claimed_at, d.claimed_at,
		       d.created_at, d.claimed_at
		from comment_deliveries d
		join events e on e.issue_key = $2 and e.type = 'comment.created' and e.payload ->> 'id' = d.comment_id::text
		where d.comment_id = $1 and d.attempt = 1
	`, reply, issue)
	return reply
}

// mirrorMessageAttempt writes the later release's mirror of the message attempt of post on the
// comment side, to s1, every column as the message side holds it, as that release's mirror copies
// each write of an attempt in the writer's own transaction.
func (rig sweepRig) mirrorMessageAttempt(post string, attempt int) {
	rig.t.Helper()
	rig.exec(`
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at, created_at,
		                                requested_by)
		select message_id, 'session:s1', attempt, delivery, session_id, state, claimed_at, created_at, requested_by
		from message_deliveries where message_id = $1 and attempt = $2
	`, post, attempt)
}
