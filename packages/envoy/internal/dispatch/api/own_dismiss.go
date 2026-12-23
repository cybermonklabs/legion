package api

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// directPersonLogin returns the canonical login of a person acting for themselves.
func directPersonLogin(actor model.Actor) string {
	if actor.Kind != "user" || actor.Act != nil {
		return ""
	}
	return model.CanonicalLogin(actor.ID)
}

// answerReadMark and messageReadMark are the settings an answer and an issue message name their
// writer's read mark in, for the user_threads trigger the row fires (user_threads_ask and
// user_threads_message, migration 20261211002449): the database's time before the write waited for
// its owner, read outside its transaction. The row's own time is its transaction's now(), which
// its event's created_at shares, and the owner wait comes before the transaction begins, so that
// time is later than every reply that committed while the write waited; the trigger moves the
// writer's mark to the time before the wait instead, so such a reply stays unread for them. A write
// that names none - the review route's answer, and every write of an earlier build - moves the
// mark to the row's own time.
const (
	answerReadMark  = "dispatch.answer_read_mark"
	messageReadMark = "dispatch.message_read_mark"
)

// readMarkedNow reads tx's now(), the time every column the transaction stamps shares, and, where
// readMark is set, names it in the same statement as the writer's read mark of the row id, in
// setting, for the rest of tx alone (readMarkColumn). The id keeps the mark to that row should tx
// write another, and is_local keeps it from the next transaction of the pooled connection.
func readMarkedNow(ctx context.Context, tx pgx.Tx, setting, id string, readMark time.Time) (time.Time, error) {
	var now time.Time
	if readMark.IsZero() {
		err := tx.QueryRow(ctx, `select now()`).Scan(&now)
		return now, err
	}
	var named string
	err := tx.QueryRow(ctx, `select now(), `+readMarkColumn(1), setting, id, readMark).Scan(&now, &named)
	return now, err
}

// readMarkColumn is the select column that names a writer's read mark, its parameters numbered
// from first: the setting ($first), set for the rest of the transaction alone (set_config's
// is_local) to a JSON object of the row's id ($first+1) and the time ($first+2), which the trigger
// reads (user_threads_read_mark).
func readMarkColumn(first int) string {
	return fmt.Sprintf(`set_config($%d, jsonb_build_object('id', $%d::text, 'at', $%d::timestamptz)::text, true)`, first, first+1, first+2)
}

// A person's own answer to an ask - through the answer route or as an approval review on the
// document - and their own decline of it take the ask's thread out of their Inbox (closeAskTx).
// Their own reply never does: a comment, a reply in a thread, an issue message or a reply under an
// Agent row leaves the thread where it is, read. A write by somebody else brings a dismissed
// thread back, unread, and the person's own write leaves it dismissed (migration 20261105093501).
//
// ownReplyDismissal dismisses the person's Reply row of the ask's thread at $3, the moment of the
// close: the answer's own `at` or the decline's, each the close transaction's now(), which its
// event's created_at shares (answerTransition, recordDecline). $4 is the close's read mark
// (askTransition.ReadMarkAt): the database's time before the close waited for the ask's owner,
// read outside its transaction, to which an answer's user_threads trigger has already moved the
// answerer's read mark (answerReadMark). The close holds that owner before its transaction begins
// (beginAskClosing), so the transaction's now(), and $3 with it, comes after the wait, and a mark
// moved there would mark read, and dismiss with the thread, a reply that committed while the close
// waited, which the person never saw. A close that names no mark, the review route's answer, leaves
// $4 null, and the mark is the transaction's now(), the answer's own `at`, to which the asks
// trigger has moved that answerer's mark too. A build before this one, which waits for the owner
// inside its transaction, moves the mark to its now() on every close, which there comes before the
// wait. Queue it after the close's row write, under the ask's owner lock. A decline writes no
// answer, so the statement moves the read mark itself, as a Dismiss does. Every writer of the
// ask's thread takes that lock first, so no other write commits between this statement and the
// close's commit, and a reply that waited for the close clears the dismissal in its own trigger. A
// reply that committed while the close waited is in this statement's snapshot, which is taken
// after the lock was granted. Its time is the moment its insert ran (migration 0065), which can be
// before or after the close's read mark. A reply stamped at or before the read mark this statement
// writes, greatest(read_through, coalesce($4, now())), is marked read and dismissed with the
// thread, at the close's own moment. One stamped later keeps the thread in the Inbox, unread, and
// the statement dismisses nothing.
// It answers how many threads it dismissed, 0 or 1: a row it updated that was already dismissed
// (a close sent from the Dismissed view) was not in the Inbox, so it is not counted. The count
// reads the row as the statement's snapshot holds it, from before the update, and that snapshot
// is current: the close took the thread's owner lock exclusively before this statement, and a
// dismissal or a restore of the thread holds that lock until it commits (lockInboxReadOwners,
// lockMarkThreads), so a restore of the row either committed before this statement started or
// waits for this write to end.
const ownReplyDismissal = `
	with dismissed as (
		update user_threads set dismissed_at = $3, read_through = greatest(read_through, coalesce($4::timestamptz, now()))
		where login = $1 and thread_id = $2 and replied_at is not null
		  and replied_at <= greatest(read_through, coalesce($4::timestamptz, now()))
		returning thread_id
	)
	select count(*) from dismissed d
	join user_threads prior on prior.login = $1 and prior.thread_id = d.thread_id
	where prior.dismissed_at is null`

// queueOwnReplyDismissal queues ownReplyDismissal of login's thread on b, dated at, with readMark
// as the close's read mark, null where it is zero, and notes how many threads it dismissed, 0 or
// 1, on ctx's request line (accesslog.NoteInboxDismissed) as the write phase runs, before the
// commit: a transaction that then fails answers outside 2xx, and the line writes no Inbox field
// for it.
func queueOwnReplyDismissal(ctx context.Context, b *store.WriteBatch, login, thread string, at, readMark time.Time) {
	var mark *time.Time
	if !readMark.IsZero() {
		mark = &readMark
	}
	b.Queue("dismiss the writer's Reply thread", ownReplyDismissal, login, thread, at, mark).QueryRow(func(row pgx.Row) error {
		var dismissed int64
		if err := row.Scan(&dismissed); err != nil {
			return err
		}
		accesslog.NoteInboxDismissed(ctx, int(dismissed))
		return nil
	})
}

// ownAgentReplyLockRoot takes the root of the Agent thread a person replies under, `for update`,
// in the reply's write phase (createStoredMessage), before ownAgentReplyMarksRead reads it.
const ownAgentReplyLockRoot = `select 1 from messages where id = $1 for update`

// ownAgentReplyMarksRead marks read, by id, the session's unread replies under the Agent thread
// root ($4) the person ($1, actor id $2) replied under, so their row stays in the Inbox, drawn
// read; it dismisses nothing. Run in its own statement after the root lock, with a fresh
// snapshot: a session reply that held the root first is visible here and is marked read, and a
// later one stays unread. The Inbox's own root filter and row facts require a direct thread with
// a session reply and supply its unread replies, so no session-wide read mark needs to move.
var ownAgentReplyMarksRead = inboxsql.MyAgentMarks + `
	roots as (
		select m.id as root_id from messages m
		where m.id = $4 and ` + inboxsql.MyAgentRootFilter("m") + `
	), eligible as materialized (
		select r.root_id, agent.session_id, agent.unread_reply_ids` + inboxsql.MyAgentRootsWithFacts + `
	)
	insert into user_agent_reply_read (login, session_id, reply_id)
	select $1, e.session_id, unread.reply_id
	from eligible e
	cross join lateral unnest(e.unread_reply_ids::uuid[]) as unread(reply_id)
	order by unread.reply_id
	on conflict do nothing`
