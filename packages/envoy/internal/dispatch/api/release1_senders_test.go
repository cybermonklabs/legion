package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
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
	statements := &laterStatements{}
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
	before := laterReleaseRows(t, database, laterPosts, laterReleaseReads...)
	mirroredBefore := laterReleaseRows(t, database, []string{mirrored}, laterReleaseCommentSide...)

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
	if after := laterReleaseRows(t, database, laterPosts, laterReleaseReads...); !maps.Equal(after, before) {
		t.Errorf("the later release's rows changed:\n%s", laterReleaseDiff(before, after))
	}
	if after := laterReleaseRows(t, database, []string{mirrored}, laterReleaseCommentSide...); !maps.Equal(after, mirroredBefore) {
		t.Errorf("the comment side the later release mirrored of this build's message changed:\n%s",
			laterReleaseDiff(mirroredBefore, after))
	}
	if keys := keysOf(sends); len(keys) > 0 {
		t.Errorf("the sweep sent %v, want nothing", keys)
	}

	reads := statements.matching("from comment_deliveries d", "order by d.created_at")
	if len(reads) < 2 {
		t.Fatalf("the sweep ran %d reads of comment_deliveries, want the undeliverable pass's and the superseded pass's", len(reads))
	}
	for _, read := range reads {
		plan := planWithoutSeqScans(t, database, read.sql, read.args...)
		for _, relation := range []string{"comments", "messages", "events"} {
			if explaintest.SeqScansRelation(t, plan, relation) {
				t.Errorf("the sweep's read scans %s whole:\n%s\n%s", relation, read.sql, explaintest.Outline(t, plan))
			}
			if unkeyed := explaintest.ScansWithoutIndexCondOf(t, plan, relation); len(unkeyed) > 0 {
				t.Errorf("the sweep's read reads %s by no index condition (%v):\n%s\n%s",
					relation, unkeyed, read.sql, explaintest.Outline(t, plan))
			}
		}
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

// laterReleaseCommentSide are the reads of the comment side of a post, by table, and
// laterReleaseReads those of every row of a post the later release wrote. Each answers its rows as
// JSON in a fixed order, or a count, with $1 the posts' ids.
var (
	laterReleaseCommentSide = []string{
		`select 'comments', coalesce(string_agg(to_jsonb(r)::text, E'\n' order by r.id), '') from comments r
		 where r.id = any($1::uuid[])`,
		`select 'comment_mentions', coalesce(string_agg(to_jsonb(r)::text, E'\n' order by r.comment_id, r.target), '')
		 from comment_mentions r where r.comment_id = any($1::uuid[])`,
		`select 'comment_deliveries', coalesce(string_agg(to_jsonb(r)::text, E'\n' order by r.comment_id, r.target, r.attempt), '')
		 from comment_deliveries r where r.comment_id = any($1::uuid[])`,
		`select 'comment receipts', count(*)::text from events
		 where type = 'comment.delivery' and payload ->> 'comment_id' = any($1::text[])`,
	}
	laterReleaseReads = append(slices.Clone(laterReleaseCommentSide),
		`select 'messages', coalesce(string_agg(to_jsonb(r)::text, E'\n' order by r.id), '') from messages r
		 where r.id = any($1::uuid[])`,
		`select 'message_deliveries', coalesce(string_agg(to_jsonb(r)::text, E'\n' order by r.message_id, r.attempt), '')
		 from message_deliveries r where r.message_id = any($1::uuid[])`,
		`select 'delivery_intents', coalesce(string_agg(to_jsonb(r)::text, E'\n' order by r.post_id, r.target, r.attempt), '')
		 from delivery_intents r where r.post_id = any($1::uuid[])`,
		`select 'message receipts', count(*)::text from events
		 where type = 'message.delivery' and payload ->> 'message_id' = any($1::text[])`,
	)
)

// laterReleaseRows is what each of reads answers of posts, by the name it answers first.
func laterReleaseRows(t *testing.T, database *store.Store, posts []string, reads ...string) map[string]string {
	t.Helper()
	rows := map[string]string{}
	for _, read := range reads {
		var name, held string
		if err := database.Pool.QueryRow(context.Background(), read, posts).Scan(&name, &held); err != nil {
			t.Fatalf("read the later release's rows: %v\n%s", err, read)
		}
		rows[name] = held
	}
	return rows
}

// laterReleaseDiff names each table whose rows differ between before and after, with both
// readings.
func laterReleaseDiff(before, after map[string]string) string {
	var diff []string
	for _, name := range slices.Sorted(maps.Keys(before)) {
		if before[name] != after[name] {
			diff = append(diff, fmt.Sprintf("%s before:\n%s\n%s after:\n%s", name, before[name], name, after[name]))
		}
	}
	return strings.Join(diff, "\n")
}

// laterStatements records every statement the server's pool runs, with its arguments, so a test
// reads the plan of exactly what the code under test ran.
type laterStatements struct {
	mu         sync.Mutex
	statements []laterStatement
}

type laterStatement struct {
	sql  string
	args []any
}

func (s *laterStatements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.statements = append(s.statements, laterStatement{sql: data.SQL, args: slices.Clone(data.Args)})
	return ctx
}

func (s *laterStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// matching is every statement recorded so far whose SQL holds each of fragments.
func (s *laterStatements) matching(fragments ...string) []laterStatement {
	s.mu.Lock()
	defer s.mu.Unlock()
	var found []laterStatement
	for _, statement := range s.statements {
		if !slices.ContainsFunc(fragments, func(fragment string) bool { return !strings.Contains(statement.sql, fragment) }) {
			found = append(found, statement)
		}
	}
	return found
}
