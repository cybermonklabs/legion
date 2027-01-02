//go:build testhooks

package apitest

import (
	"context"
	"testing"
)

func DismissedScaleCommentPairs(t *testing.T, shape *DismissedScaleShape, label string, count, olderThan int) {
	t.Helper()
	ctx := context.Background()
	const batch = 10_000
	for first := 1; first <= count; first += batch {
		last := min(first+batch-1, count)
		tag, err := shape.Database.Pool.Exec(ctx, `
			with roots as (
				insert into comments (issue_key, author, body, created_at)
				select $1, jsonb_build_object('kind', 'user', 'id', $2::text),
				       $3::text || ' root ' || g,
				       now() - (($6::int + 2 * g + 1) || ' minutes')::interval
				from generate_series($4::int, $5::int) g
				returning id, body, created_at
			)
			insert into comments (issue_key, author, body, reply_to, created_at)
			select $1, jsonb_build_object('kind', 'session', 'id', $7::text),
			       replace(roots.body, ' root ', ' reply '), roots.id,
			       roots.created_at + interval '1 minute'
			from roots
		`, shape.Issue, DismissedScaleLogin, label, first, last, olderThan, DismissedScaleSession)
		if err != nil {
			t.Fatalf("seed %s threads %d-%d: %v", label, first, last, err)
		}
		if tag.RowsAffected() != int64(last-first+1) {
			t.Fatalf("seeded %d %s replies, want %d", tag.RowsAffected(), label, last-first+1)
		}
	}
}

func DismissedScaleMessagePairs(t *testing.T, shape *DismissedScaleShape, label string, count, olderThan int) {
	t.Helper()
	ctx := context.Background()
	tag, err := shape.Database.Pool.Exec(ctx, `
		with roots as (
			insert into messages (issue_key, author, body, target, created_at)
			select null, jsonb_build_object('kind', 'user', 'id', $1::text),
			       $2::text || ' ask ' || g, 'session:' || $3::text,
			       now() - (($5::int + 2 * g + 1) || ' minutes')::interval
			from generate_series(1, $4::int) g
			returning id, body, created_at
		)
		insert into messages (issue_key, author, body, in_reply_to, target, created_at)
		select null, jsonb_build_object('kind', 'session', 'id', $3::text),
		       replace(roots.body, ' ask ', ' answer '), roots.id, 'session:' || $3::text,
		       roots.created_at + interval '1 minute'
		from roots
	`, DismissedScaleLogin, label, DismissedScaleSession, count, olderThan)
	if err != nil {
		t.Fatalf("seed %s threads: %v", label, err)
	}
	if tag.RowsAffected() != int64(count) {
		t.Fatalf("seeded %d %s replies, want %d", tag.RowsAffected(), label, count)
	}
	SeedExec(t, shape.Database, "the "+label+" messages' nodes", `
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, parties)
		select 'message', id::text, 'message', 'project', 'live', created_at, author, 0, array['person:' || $1::text, target]
		from messages where target = 'session:' || $2::text and starts_with(body, $3::text || ' ')
		on conflict do nothing
	`, DismissedScaleLogin, DismissedScaleSession, label)
}

func MarkDismissedScaleThreads(t *testing.T, shape *DismissedScaleShape, count int) {
	t.Helper()
	tag, err := shape.Database.Pool.Exec(context.Background(), `
		with ordered as (
			select thread_id, row_number() over (order by replied_at desc, thread_id desc) as n
			from user_threads
			where login = $1 and thread_id in (
				select c.id from comments c where c.issue_key = $2 and c.body like $3
			)
		)
		update user_threads u
		set dismissed_at = now() - (ordered.n || ' minutes')::interval,
		    read_through = greatest(u.read_through, now() - (ordered.n || ' minutes')::interval)
		from ordered
		where u.login = $1 and u.thread_id = ordered.thread_id
	`, DismissedScaleLogin, shape.Issue, DismissedScalePileLabel+" root %")
	if err != nil {
		t.Fatalf("dismiss the pile: %v", err)
	}
	if tag.RowsAffected() != int64(count) {
		t.Fatalf("dismissed %d threads, want the pile's %d", tag.RowsAffected(), count)
	}
}

func DismissedScaleStrings(t *testing.T, shape *DismissedScaleShape, statement string, args ...any) []string {
	t.Helper()
	rows, err := shape.Database.Pool.Query(context.Background(), statement, args...)
	if err != nil {
		t.Fatalf("read %s: %v", statement, err)
	}
	defer rows.Close()
	read := []string{}
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			t.Fatalf("scan a row of %s: %v", statement, err)
		}
		read = append(read, value)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read %s: %v", statement, err)
	}
	return read
}
