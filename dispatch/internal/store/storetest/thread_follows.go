package storetest

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

// ThreadFollow is a session that follows the thread of the root comment Root, or that left it. A zero Since is the time of the
// write.
type ThreadFollow struct {
	Root    string
	Session string
	Follows bool
	Since   time.Time
}

// FollowThreads stores follows as a release that writes comment_thread_follows alone does: each row, and behind it the event
// that says who gave the command, in one transaction. No outbox publishes the events.
func FollowThreads(t testing.TB, database *store.Store, follows ...ThreadFollow) {
	t.Helper()
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		for _, follow := range follows {
			since := &follow.Since
			if follow.Since.IsZero() {
				since = nil
			}
			if _, err := tx.Exec(ctx, `
				with stored as (
					insert into comment_thread_follows as held (comment_id, session_id, follows, since)
					values ($1, $2, $3, coalesce($4, clock_timestamp()))
					on conflict (comment_id, session_id) do update set follows = excluded.follows, since = excluded.since
					returning held.*
				), issue as (
					update issues set last_seq = last_seq + 1 where key = (select issue_key from comments where id = $1) returning last_seq
				), document as (
					update artifacts set last_seq = last_seq + 1 where id = (select artifact_id from comments where id = $1) returning last_seq
				), written as (
					insert into events (issue_key, artifact_id, seq, type, actor, payload, notify, created_at)
					select comment.issue_key, comment.artifact_id, coalesce((select last_seq from issue), (select last_seq from document)),
					       case when stored.follows then 'thread.follower_added' else 'thread.follower_removed' end, who.actor,
					       jsonb_build_object('comment_id', stored.comment_id, 'session_id', stored.session_id, 'by', who.actor),
					       false, stored.since
					from stored join comments comment on comment.id = stored.comment_id
					cross join lateral (select jsonb_build_object('kind', 'session', 'id', stored.session_id) as actor) who
					returning id
				)
				insert into event_delivery_state (id, published_at) select id, now() from written
			`, follow.Root, follow.Session, follow.Follows, since); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("store the follows %+v: %v", follows, err)
	}
}
