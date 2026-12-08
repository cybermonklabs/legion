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

// A person's own answer or reply takes its thread out of their Inbox: an answer (closeAskTx), a
// comment on an ask or a reply comment (writeComment), and a reply to a message
// (createStoredMessage), on an issue a Reply thread's user_threads row, on none an Agent thread's
// user_agent_thread_dismissed row. Each writer queues its dismissal right after its record in the
// thread (inboxwrite.Recording.Queue), in the same batch: that record's step 5 moves the writer's
// own row and read mark (inboxwrite's queueKeepRow), which the Reply dismissal reads, and no event
// is appended between the record and the dismissal, so its tuples carry the write's event
// (graphstore.LatestEvent). Each statement states the dismissed tuple, and an Agent dismissal the
// reply_read tuple of each reply it marks read, for the rows it wrote and no other, from their
// returning (graphstore.MarkArm), so the projection and the store commit together (R9). Each
// statement then answers how many threads it dismissed, which its request line names
// (queueOwnDismissal).

// directPersonLogin returns the canonical login of a person acting for themselves.
func directPersonLogin(actor model.Actor) string {
	if actor.Kind != "user" || actor.Act != nil {
		return ""
	}
	return model.CanonicalLogin(actor.ID)
}

// ownReplyDismissal dismisses the writer's Reply thread: $1 the login, $2 the thread, $3 the
// write's moment. The record advances the writer's read mark to the write's moment. An answer or
// issue message can have an older timestamp than a reply that committed while it waited for the
// lock, so dismiss only if another actor replied and the row is no longer unread. Its rows end the
// statement's own arms (queueOwnReplyDismissal).
//
// The statement answers how many threads it dismissed, 0 or 1: a row it updated that was already
// dismissed (a reply sent from the Dismissed view) was not in the Inbox, so it is not counted. The
// count reads the row as the statement's snapshot holds it, from before the update, and that
// snapshot is current: the write took the thread's owner lock exclusively before this statement,
// and a dismissal or a restore of the thread holds that lock until it commits
// (lockInboxReadOwners, lockMarkThreads), so a restore of the row either committed before this
// statement started or waits for this write to end.
const ownReplyDismissal = `
	with dismissed as (
		update user_threads set dismissed_at = $3
		where login = $1 and thread_id = $2 and replied_at is not null and not unread
		returning login, dismissed_at as at, thread_id::text as to_id, thread_id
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

// queueOwnReplyDismissal queues ownReplyDismissal of login's row on the thread kind/thread, at the
// write's moment, with the dismissed tuple of the row it changed, made by who, and notes how many
// threads it dismissed, 0 or 1 (queueOwnDismissal): the rows it updated that its snapshot holds
// undismissed.
func queueOwnReplyDismissal(ctx context.Context, b *store.WriteBatch, login, kind, thread string, at time.Time, who model.Actor) error {
	mark, params, err := graphstore.MarkArm(4, "dismissed", graphstore.TupleDismissed, kind, who, graphstore.LatestEvent)
	if err != nil {
		return fmt.Errorf("record %s's dismissal of %s/%s: %w", login, kind, thread, err)
	}
	queueOwnDismissal(ctx, b, "dismiss the writer's Reply thread", ownReplyDismissal+`
	`+mark+`
	select count(*) from dismissed d
	join user_threads prior on prior.login = $1 and prior.thread_id = d.thread_id
	where prior.dismissed_at is null`, append([]any{login, thread, at}, params...)...)
	return nil
}

const ownAgentDismissalLockRoot = `select 1 from messages where id = $1 for update`

// Run in its own statement after the root lock, with a fresh snapshot. A session reply
// that held the root first is visible here; a later session reply clears the mark.
// The Inbox's own root filter and row facts require a one-off thread with a session
// reply and supply its unread replies, so no session-wide read mark needs to move.
// $1 is the login, $2 the actor's id, $3 no session filter, $4 the root and $5 the write's moment.
// Each row it writes is marked at its mark's moment where the login fits the store, as the dismiss
// route marks them (inboxDismissMarkAgentThreads, inboxReadMarkAgentReplies), and its rows end the
// statement's own arms (queueOwnAgentDismissal).
//
// It answers how many roots it dismissed, 0 or 1: the roots whose mark the upsert inserted, which
// it returns with xmax 0. The replies it marks read are rows of user_agent_reply_read, a thread's
// unread replies and not threads, so they are not counted, and a root that already carried a mark
// (a reply sent from the Dismissed view) was not in the Inbox: the upsert updates that mark, so
// it is not counted either. The count is read off the upsert's rows, not off the statement's
// snapshot: a restore of the release before holds the person's marks lock shared, as this write
// does, and takes no root lock (inboxRestoreSettleAgentRoots), so it can delete the mark and commit
// while the upsert waits on that row, and the snapshot taken before the wait still holds the
// deleted mark that the upsert then inserts anew.
var ownAgentDismissal = myAgentMarks + `
	roots as (
		select m.id as root_id from messages m
		where m.id = $4 and ` + myAgentRootFilter("m") + `
	), eligible as materialized (
		select r.root_id, agent.session_id, agent.unread_reply_ids` + myAgentRootsWithFacts + `
	), marked as (
		insert into user_agent_thread_dismissed (login, message_id, dismissed_at, tuples_stored_at)
		select $1, root_id, $5::timestamptz, case when ` + graphstore.AddressFitsSQL(`$1::text`) + ` then $5::timestamptz end
		from eligible
		on conflict (login, message_id) do update
			set dismissed_at = excluded.dismissed_at, tuples_stored_at = excluded.tuples_stored_at
		returning login, dismissed_at as at, message_id::text as to_id, message_id, xmax = 0 as inserted
	), replies_read as (
		insert into user_agent_reply_read (login, session_id, reply_id, tuples_stored_at)
		select $1, e.session_id, unread.reply_id, case when ` + graphstore.AddressFitsSQL(`$1::text`) + ` then $5::timestamptz end
		from marked m join eligible e on e.root_id = m.message_id
		cross join lateral unnest(e.unread_reply_ids::uuid[]) as unread(reply_id)
		order by unread.reply_id
		on conflict do nothing
		returning login, tuples_stored_at as at, reply_id::text as to_id
	),`

// queueOwnAgentDismissal queues ownAgentDismissal of login's Agent thread at root, written by
// actor at the write's moment, with the dismissed tuple of the row it wrote and the reply_read
// tuple of each reply it marked read, and notes how many threads it dismissed, 0 or 1
// (queueOwnDismissal): the roots whose mark it inserted.
func queueOwnAgentDismissal(ctx context.Context, b *store.WriteBatch, login string, actor model.Actor, root string, at time.Time) error {
	const first = 6
	dismissed, dismissedParams, err := graphstore.MarkArm(first, "marked", graphstore.TupleDismissed, graphstore.KindMessage, actor, graphstore.LatestEvent)
	if err != nil {
		return fmt.Errorf("record %s's dismissal of message %s: %w", login, root, err)
	}
	read, readParams, err := graphstore.MarkArm(first+len(dismissedParams), "replies_read", graphstore.TupleReplyRead, graphstore.KindMessage, actor, graphstore.LatestEvent)
	if err != nil {
		return fmt.Errorf("record %s's reads of the replies under message %s: %w", login, root, err)
	}
	args := append([]any{login, actor.ID, nil, root, at}, dismissedParams...)
	queueOwnDismissal(ctx, b, "dismiss the writer's Agent thread", ownAgentDismissal+`
	`+dismissed+`,
	`+read+`
	select count(*) filter (where inserted) from marked`, append(args, readParams...)...)
	return nil
}
