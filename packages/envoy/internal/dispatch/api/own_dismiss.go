package api

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A person's own answer to an ask - through the answer route or as an approval review on the
// document - and their own decline of it take the ask's thread out of their Inbox (closeAskTx).
// Their own reply never does: a comment, a reply in a thread, an issue message or a reply under an
// Agent row leaves the thread where it is, read. A write by somebody else brings a dismissed
// thread back, unread, and the person's own write leaves it dismissed (migration 20261105093501).
// The close's dismissal and an Agent reply's read marks follow their record in the thread
// (inboxwrite.Recording.Queue), under the same event (graphstore.LatestEvent). Each statement
// states the tuples of the rows it wrote, from their returning (graphstore.MarkArm), so the
// projection and the store commit together. Only a close notes a dismissal count on its request
// line (queueOwnDismissal).

// directPersonLogin returns the canonical login of a person acting for themselves.
func directPersonLogin(actor model.Actor) string {
	if actor.Kind != "user" || actor.Act != nil {
		return ""
	}
	return model.CanonicalLogin(actor.ID)
}

// ownReplyDismissal dismisses the person's Reply row of the ask's thread at $3, the moment of the
// close: the answer's own `at` or the decline's, each the close transaction's now()
// (answerTransition, recordDecline). Queue it after the close's record in the thread, under the
// ask's owner lock. An answer's record moves the writer's read mark; a decline's record only
// takes part, so this statement moves the mark too, as a Dismiss does. That now() is when the close's
// transaction began, before it waited for the lock. Every writer of the ask's thread takes that
// lock first, so no other write commits between this statement and the close's commit, and a
// reply that waited for the close clears the dismissal in its own record. A reply that committed
// while the close waited is in this statement's snapshot, taken after the lock was granted. Its
// time is the moment its insert ran, which can be before or after the close's now(). A reply
// stamped at or before greatest(read_through, now()) is marked read and dismissed with the thread.
// One stamped later keeps the thread in the Inbox, unread, and the statement dismisses nothing.
// It answers how many threads it dismissed, 0 or 1: a row already dismissed was not in the Inbox,
// so it is not counted. The count reads the row as the statement's snapshot holds it, from before
// the update, and that snapshot is current: the close took the thread's owner lock exclusively,
// and a dismissal or restore holds that lock until it commits (lockInboxReadOwners,
// lockMarkThreads), so a restore either committed before this statement or waits for this close.
const ownReplyDismissal = `
	with dismissed as (
		update user_threads set dismissed_at = $3, read_through = greatest(read_through, now())
		where login = $1 and thread_id = $2 and replied_at is not null
		  and replied_at <= greatest(read_through, now())
		returning login, dismissed_at as at, thread_id::text as to_id, thread_id, read_through,
		          read_through > (select prior.read_through from user_threads prior
		                          where prior.login = $1 and prior.thread_id = $2) as read_moved
	),`

// queueOwnDismissal queues sql with args on b, as what: an own write's dismissal, which answers
// one row, how many threads it dismissed. It notes that count on ctx's request line
// (accesslog.NoteInboxDismissed) as the write phase runs, before the commit: a transaction that
// then fails answers outside 2xx, and the line writes no Inbox field for it.
func queueOwnDismissal(ctx context.Context, b *store.WriteBatch, what, sql string, args ...any) {
	b.Queue(what, sql, args...).QueryRow(func(row pgx.Row) error {
		var dismissed int64
		if err := row.Scan(&dismissed); err != nil {
			return err
		}
		accesslog.NoteInboxDismissed(ctx, int(dismissed))
		return nil
	})
}

// queueOwnReplyDismissal queues the close's dismissal and any read mark it moved, with the tuples
// of exactly those rows, under the close's event. It notes how many threads it newly dismissed,
// 0 or 1 (queueOwnDismissal): the rows its snapshot holds undismissed.
func queueOwnReplyDismissal(ctx context.Context, b *store.WriteBatch, login, kind, thread string, at time.Time, who model.Actor) error {
	dismissed, dismissedParams, err := graphstore.MarkArm(4, "dismissed", graphstore.TupleDismissed, kind, who, graphstore.LatestEvent)
	if err != nil {
		return fmt.Errorf("record %s's dismissal of %s/%s: %w", login, kind, thread, err)
	}
	read, readParams, err := graphstore.MarkArm(4+len(dismissedParams), "read_marks", graphstore.TupleReadThrough, kind, who, graphstore.LatestEvent)
	if err != nil {
		return fmt.Errorf("record %s's read mark on %s/%s: %w", login, kind, thread, err)
	}
	args := append([]any{login, thread, at}, dismissedParams...)
	queueOwnDismissal(ctx, b, "dismiss the writer's Reply thread", ownReplyDismissal+`
	read_marks as (
		select login, read_through as at, to_id from dismissed where read_moved
	),
	`+dismissed+`,
	`+read+`
	select count(*) from dismissed d
	join user_threads prior on prior.login = $1 and prior.thread_id = d.thread_id
	where prior.dismissed_at is null`, append(args, readParams...)...)
	return nil
}

// ownAgentReplyLockRoot takes the root of the Agent thread a person replies under, `for update`,
// before the reply's record is planned (createStoredMessage) and ownAgentReplyMarksRead reads it.
const ownAgentReplyLockRoot = `select 1 from messages where id = $1 for update`

// ownAgentReplyMarksRead marks read, by id, the session's unread replies under the Agent thread
// root ($4) the person ($1, actor id $2) replied under, so their row stays in the Inbox, drawn
// read; it dismisses nothing. Run in its own statement after the root lock, with a fresh
// snapshot: a session reply that held the root first is visible here and is marked read, and a
// later one stays unread. The Inbox's own root filter and row facts require a one-off thread with
// a session reply and supply its unread replies, so no session-wide read mark needs to move.
// Each row is marked at the write's moment ($5) where the login fits the store, as the read route
// marks its rows (inboxReadMarkAgentReplies), and returned for its reply_read tuple.
var ownAgentReplyMarksRead = myAgentMarks + `
	roots as (
		select m.id as root_id from messages m
		where m.id = $4 and ` + myAgentRootFilter("m") + `
	), eligible as materialized (
		select r.root_id, agent.session_id, agent.unread_reply_ids` + myAgentRootsWithFacts + `
	), replies_read as (
		insert into user_agent_reply_read (login, session_id, reply_id, tuples_stored_at)
		select $1, e.session_id, unread.reply_id, case when ` + graphstore.AddressFitsSQL(`$1::text`) + ` then $5::timestamptz end
		from eligible e
		cross join lateral unnest(e.unread_reply_ids::uuid[]) as unread(reply_id)
		order by unread.reply_id
		on conflict do nothing
		returning login, tuples_stored_at as at, reply_id::text as to_id
	),`

// queueOwnAgentReplyMarksRead queues the read marks of login's Agent thread at root and the
// reply_read tuples of exactly the rows it inserted, under the reply's event. It dismisses no
// thread, so it records no dismissal count.
func queueOwnAgentReplyMarksRead(b *store.WriteBatch, login string, actor model.Actor, root string, at time.Time) error {
	read, params, err := graphstore.MarkArm(6, "replies_read", graphstore.TupleReplyRead, graphstore.KindMessage, actor, graphstore.LatestEvent)
	if err != nil {
		return fmt.Errorf("record %s's reads of the replies under message %s: %w", login, root, err)
	}
	b.Queue("mark the writer's Agent thread read", ownAgentReplyMarksRead+`
	`+read+`
	select count(*) from replies_read`, append([]any{login, actor.ID, nil, root, at}, params...)...)
	return nil
}
