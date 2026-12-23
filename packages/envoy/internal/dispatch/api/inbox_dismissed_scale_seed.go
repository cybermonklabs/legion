package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// seedDismissedScale builds and checks one corpus on a database owned by the caller.
func seedDismissedScale(ctx context.Context, out io.Writer, shape *dismissedScaleShape) error {
	started := time.Now()
	if _, err := originPost[json.RawMessage](ctx, shape.handler, "/api/v1/projects", http.StatusCreated, map[string]string{
		"key": "SCALE", "name": "SCALE project",
	}); err != nil {
		return err
	}
	issue, err := originPost[model.Issue](ctx, shape.handler, "/api/v1/issues", http.StatusCreated, map[string]string{
		"project": "SCALE", "title": "A pile of dismissed threads", "spec": "A spec",
	})
	if err != nil {
		return err
	}
	shape.issue = issue.Key
	const privateProject = "HUSH"
	if _, err := originPost[json.RawMessage](ctx, shape.handler, "/api/v1/projects", http.StatusCreated, map[string]string{
		"key": privateProject, "name": privateProject,
	}); err != nil {
		return err
	}
	tag, err := shape.database.Pool.Exec(ctx, `update projects set owner = 'bob', visibility = 'private' where key = $1`, privateProject)
	if err != nil || tag.RowsAffected() != 1 {
		return fmt.Errorf("seed a private project the reader cannot see: %d rows, error %v", tag.RowsAffected(), err)
	}

	// The pile first, so the statement that writes the dismissal marks can take every row of the
	// caller's: at this point they are the pile and nothing else.
	if shape.dismissedReplies > 0 {
		if err := dismissedScaleCommentPairs(ctx, shape, dismissedScalePileLabel, shape.dismissedReplies, dismissedScalePileAge); err != nil {
			return err
		}
		if err := markDismissedScaleThreads(ctx, shape, shape.dismissedReplies); err != nil {
			return err
		}
	}
	if shape.dismissedAgents > 0 {
		if err := dismissedScaleMessagePairs(ctx, shape, dismissedScaleAgentPileLabel, shape.dismissedAgents, dismissedScaleAgentAge); err != nil {
			return err
		}
		if err := markDismissedScaleAgentThreads(ctx, shape, shape.dismissedAgents); err != nil {
			return err
		}
	}

	// The Inbox has 540 Reply threads (270 read) and 60 Agent threads (30 read). Mark all read
	// also works over the older 1,000 threads.
	if err := dismissedScaleCommentPairs(ctx, shape, dismissedScaleInboxLabel, dismissedScaleInboxReplies, dismissedScaleInboxAge); err != nil {
		return err
	}
	if err := readDismissedScaleThreads(ctx, shape, dismissedScaleInboxLabel, dismissedScaleReadReplies); err != nil {
		return err
	}
	if err := dismissedScaleMessagePairs(ctx, shape, dismissedScaleAgentInboxLabel, dismissedScaleInboxAgents, dismissedScaleInboxAge); err != nil {
		return err
	}
	if err := readDismissedScaleAgentThreads(ctx, shape, dismissedScaleAgentInboxLabel, dismissedScaleReadAgents); err != nil {
		return err
	}
	if err := dismissedScaleCommentPairs(ctx, shape, dismissedScaleMarkLabel, dismissedScaleMarkAll, dismissedScaleMarkAge); err != nil {
		return err
	}

	// Statistics, as a production table has them: without them the planner reads this seed as the
	// 24-row fixture every other test in this package leaves behind.
	if _, err := shape.database.Pool.Exec(ctx, "vacuum analyze"); err != nil {
		return fmt.Errorf("analyze %s: %w", shape.name, err)
	}
	if err := assertDismissedScaleSeed(ctx, shape); err != nil {
		return err
	}
	if shape.dismissRows, err = dismissedScaleDismissTargets(ctx, shape); err != nil {
		return err
	}
	if shape.unreadThreads, err = dismissedScaleUnreadThreads(ctx, shape); err != nil {
		return err
	}
	if shape.unreadReplies, err = dismissedScaleUnreadAgentReplies(ctx, shape); err != nil {
		return err
	}
	if shape.dismissedReplies+shape.dismissedAgents > dismissedScaleCursorDepth {
		if shape.deepCursor, err = dismissedScaleDeepCursor(ctx, shape); err != nil {
			return err
		}
	}
	fmt.Fprintf(out, "seeded %s in %s: %d dismissed Reply threads, %d dismissed Agent threads, %d in the Inbox (%d unread)\n",
		shape.name, time.Since(started).Round(time.Millisecond), shape.dismissedReplies, shape.dismissedAgents,
		dismissedScaleInboxRows(), dismissedScaleUnreadRows())
	return nil
}

// dismissedScaleCommentPairs writes count comment threads: a root by the caller and a reply by the
// session under it, so the triggers of migrations 0095 to 0097 make the user_threads row and its
// generated unread column, which is how e2e/inbox-threads.ts seeds the same rows in bulk. Thread g
// is olderThan + 2g minutes old. It is written in batches so one statement never holds the whole
// pile.
func dismissedScaleCommentPairs(ctx context.Context, shape *dismissedScaleShape, label string, count, olderThan int) error {
	const batch = 10_000
	for first := 1; first <= count; first += batch {
		last := min(first+batch-1, count)
		tag, err := shape.database.Pool.Exec(ctx, `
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
		`, shape.issue, dismissedScaleLogin, label, first, last, olderThan, dismissedScaleSession)
		if err != nil {
			return fmt.Errorf("seed %s threads %d-%d: %w", label, first, last, err)
		}
		if tag.RowsAffected() != int64(last-first+1) {
			return fmt.Errorf("seeded %d %s replies, want %d", tag.RowsAffected(), label, last-first+1)
		}
	}
	return nil
}

// dismissedScaleMessagePairs writes count Agent threads, each with a direct message and a reply.
func dismissedScaleMessagePairs(ctx context.Context, shape *dismissedScaleShape, label string, count, olderThan int) error {
	tag, err := shape.database.Pool.Exec(ctx, `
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
	`, dismissedScaleLogin, label, dismissedScaleSession, count, olderThan)
	if err != nil {
		return fmt.Errorf("seed %s threads: %w", label, err)
	}
	if tag.RowsAffected() != int64(count) {
		return fmt.Errorf("seeded %d %s replies, want %d", tag.RowsAffected(), label, count)
	}
	return nil
}

// markDismissedScaleThreads writes the dismissal the route writes on every Reply row the caller
// has: the mark, and the read mark moved to it, which is what dismissInboxReplyThreads does, so
// none of the pile counts as unread. The marks are one a minute, newest reply dismissed most
// recently, so the Dismissed view's order is the index's own and a page 50,000 deep is a real
// cursor rather than one timestamp's worth of ties.
func markDismissedScaleThreads(ctx context.Context, shape *dismissedScaleShape, count int) error {
	tag, err := shape.database.Pool.Exec(ctx, `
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
	`, dismissedScaleLogin, shape.issue, dismissedScalePileLabel+" root %")
	if err != nil {
		return fmt.Errorf("dismiss the pile: %w", err)
	}
	if tag.RowsAffected() != int64(count) {
		return fmt.Errorf("dismissed %d threads, want the pile's %d", tag.RowsAffected(), count)
	}
	return nil
}

// markDismissedScaleAgentThreads writes the Agent half's dismissal: one user_agent_thread_dismissed
// row per root, at or after the newest reply the session wrote there, and the replies marked read
// by id, which is what a dismissal writes so a dismissed thread counts as unread nowhere. The marks
// are one every ten minutes, so they interleave with the Reply half's and a Dismissed page holds
// both kinds.
func markDismissedScaleAgentThreads(ctx context.Context, shape *dismissedScaleShape, count int) error {
	tag, err := shape.database.Pool.Exec(ctx, `
		insert into user_agent_thread_dismissed (login, message_id, dismissed_at)
		select $1, ordered.id,
		       now() - (($3::int * ordered.n) || ' minutes')::interval
		from (
			select root.id, row_number() over (order by root.created_at desc, root.id desc) as n
			from messages root
			where root.in_reply_to is null and root.target = 'session:' || $2
			  and root.body like $4
		) ordered
	`, dismissedScaleLogin, dismissedScaleSession, dismissedScaleAgentStep, dismissedScaleAgentPileLabel+" ask %")
	if err != nil {
		return fmt.Errorf("dismiss the agent pile: %w", err)
	}
	if tag.RowsAffected() != int64(count) {
		return fmt.Errorf("dismissed %d agent threads, want %d", tag.RowsAffected(), count)
	}
	return readDismissedScaleAgentThreads(ctx, shape, dismissedScaleAgentPileLabel, count)
}

// readDismissedScaleThreads marks the oldest count threads of one label read, as a person who has
// read a thread and left it in their Inbox has them: read_through at the newest reply, so the row
// is no longer unread and still in the Inbox.
func readDismissedScaleThreads(ctx context.Context, shape *dismissedScaleShape, label string, count int) error {
	tag, err := shape.database.Pool.Exec(ctx, `
		update user_threads set read_through = replied_at
		where login = $1 and thread_id in (
			select c.id from comments c
			where c.issue_key = $2 and c.body like $3
			order by c.created_at
			limit $4::int
		)
	`, dismissedScaleLogin, shape.issue, label+" root %", count)
	if err != nil {
		return fmt.Errorf("read %d %s threads: %w", count, label, err)
	}
	if tag.RowsAffected() != int64(count) {
		return fmt.Errorf("read %d %s threads, want %d", tag.RowsAffected(), label, count)
	}
	return nil
}

// readDismissedScaleAgentThreads marks the oldest count Agent threads of one label read the way
// the Inbox marks one: the session's replies read by id, which is what leaves the root out of the
// unread set without moving any session's own read mark.
func readDismissedScaleAgentThreads(ctx context.Context, shape *dismissedScaleShape, label string, count int) error {
	tag, err := shape.database.Pool.Exec(ctx, `
		insert into user_agent_reply_read (login, session_id, reply_id)
		select $1, $2, reply.id
		from messages reply
		join messages root on root.id = reply.in_reply_to
		where root.body like $3
		order by root.created_at
		limit $4::int
		on conflict do nothing
	`, dismissedScaleLogin, dismissedScaleSession, label+" ask %", count)
	if err != nil {
		return fmt.Errorf("read %d %s agent threads: %w", count, label, err)
	}
	if tag.RowsAffected() != int64(count) {
		return fmt.Errorf("read %d %s agent threads, want %d", tag.RowsAffected(), label, count)
	}
	return nil
}

// assertDismissedScaleSeed holds the seed to its counts, in the tables the triggers keep and
// through the routes themselves, before anything is timed.
func assertDismissedScaleSeed(ctx context.Context, shape *dismissedScaleShape) error {
	for _, counted := range []struct {
		what      string
		statement string
		want      int64
	}{
		{"dismissed Reply threads", `select count(*) from user_threads where login = $1 and dismissed_at is not null`,
			int64(shape.dismissedReplies)},
		{"dismissed Agent threads", `select count(*) from user_agent_thread_dismissed where login = $1`,
			int64(shape.dismissedAgents)},
		{"undismissed Reply threads", `select count(*) from user_threads where login = $1 and replied_at is not null and dismissed_at is null`,
			int64(dismissedScaleInboxReplies + dismissedScaleMarkAll)},
		{"unread Reply threads", `select count(*) from user_threads where login = $1 and unread`,
			int64(dismissedScaleInboxReplies - dismissedScaleReadReplies + dismissedScaleMarkAll)},
	} {
		var got int64
		if err := shape.database.Pool.QueryRow(ctx, counted.statement, dismissedScaleLogin).Scan(&got); err != nil {
			return fmt.Errorf("count %s on %s: %w", counted.what, shape.name, err)
		}
		if got != counted.want {
			return fmt.Errorf("%s on %s: %d rows, want %d", counted.what, shape.name, got, counted.want)
		}
	}
	// The routes' own reading of the same seed, both halves together: what each state answers is
	// what the measurement then times.
	for _, state := range []struct {
		query string
		total int
	}{
		{"?kind=reply,agent&state=inbox", dismissedScaleInboxRows()},
		{"?kind=reply,agent&state=unread&limit=1", dismissedScaleUnreadRows()},
		// The Dismissed view answers no count of the pile: its total is the page it holds, and the
		// pile itself is asserted above, in the tables the marks live in.
		{"?kind=reply,agent&state=dismissed",
			min(shape.dismissedReplies+shape.dismissedAgents, myRepliesDismissedPage)},
	} {
		_, page, err := readDismissedScalePage(ctx, shape, state.query)
		if err != nil {
			return err
		}
		if page.Total != state.total {
			return fmt.Errorf("%s on %s answered total=%d, want %d", state.query, shape.name, page.Total, state.total)
		}
	}
	return nil
}

// dismissedScaleDismissTargets is the 120 rows one dismissal names: threads the seed marked read
// and left in the Inbox, so dismissing and restoring them 20 times moves no read mark and leaves
// every other operation's answer the same.
func dismissedScaleDismissTargets(ctx context.Context, shape *dismissedScaleShape) ([]string, error) {
	threads, err := dismissedScaleStrings(ctx, shape, `
		select thread_id::text from user_threads
		where login = $1 and dismissed_at is null and not unread
		order by thread_id
		limit `+fmt.Sprint(dismissedScaleDismissRows), dismissedScaleLogin)
	if err != nil {
		return nil, err
	}
	if len(threads) != dismissedScaleDismissRows {
		return nil, fmt.Errorf("found %d read threads to dismiss on %s, want %d", len(threads), shape.name, dismissedScaleDismissRows)
	}
	return threads, nil
}

// dismissedScaleUnreadThreads and dismissedScaleUnreadAgentReplies are what one Mark all read
// marks, which the run after it puts back.
func dismissedScaleUnreadThreads(ctx context.Context, shape *dismissedScaleShape) ([]string, error) {
	threads, err := dismissedScaleStrings(ctx, shape, `
		select thread_id::text from user_threads where login = $1 and unread order by thread_id
	`, dismissedScaleLogin)
	if err != nil {
		return nil, err
	}
	want := dismissedScaleInboxReplies - dismissedScaleReadReplies + dismissedScaleMarkAll
	if len(threads) != want {
		return nil, fmt.Errorf("found %d unread threads on %s, want %d", len(threads), shape.name, want)
	}
	return threads, nil
}

func dismissedScaleUnreadAgentReplies(ctx context.Context, shape *dismissedScaleShape) ([]string, error) {
	replies, err := dismissedScaleStrings(ctx, shape, `
		select reply.id::text
		from messages reply
		join messages root on root.id = reply.in_reply_to
		where root.body like $2
		  and not exists (
			select 1 from user_agent_reply_read r where r.login = $1 and r.reply_id = reply.id
		  )
		order by reply.id
	`, dismissedScaleLogin, dismissedScaleAgentInboxLabel+" ask %")
	if err != nil {
		return nil, err
	}
	want := dismissedScaleInboxAgents - dismissedScaleReadAgents
	if len(replies) != want {
		return nil, fmt.Errorf("found %d unread agent replies on %s, want %d", len(replies), shape.name, want)
	}
	return replies, nil
}

// dismissedScaleDeepCursor is the cursor a page 50,000 rows deep resumes from: the row at that
// depth of the merged order both halves answer in, read the way the route merges them - newest
// dismissal first, ties by id descending.
func dismissedScaleDeepCursor(ctx context.Context, shape *dismissedScaleShape) (string, error) {
	var at time.Time
	var id string
	if err := shape.database.Pool.QueryRow(ctx, `
		select at, id from (
			select dismissed_at as at, thread_id::text as id from user_threads
			where login = $1 and dismissed_at is not null
			union all
			select dismissed_at, message_id::text from user_agent_thread_dismissed where login = $1
		) dismissed
		order by at desc, id desc
		offset $2::int limit 1
	`, dismissedScaleLogin, dismissedScaleCursorDepth-1).Scan(&at, &id); err != nil {
		return "", fmt.Errorf("read the cursor %d deep: %w", dismissedScaleCursorDepth, err)
	}
	return at.UTC().Format(time.RFC3339Nano) + "," + id, nil
}

func dismissedScaleStrings(ctx context.Context, shape *dismissedScaleShape, statement string, args ...any) ([]string, error) {
	rows, err := shape.database.Pool.Query(ctx, statement, args...)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", statement, err)
	}
	defer rows.Close()
	read := []string{}
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			return nil, fmt.Errorf("scan a row of %s: %w", statement, err)
		}
		read = append(read, value)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read %s: %w", statement, err)
	}
	return read, nil
}
