package api

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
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

// Queue this after the write's user_threads trigger, under the same owner lock. The
// trigger advances the writer's read mark using the write's timestamp. An answer or issue
// message can have an older timestamp than a reply that committed while it waited for
// the lock, so dismiss only if another actor replied and the row is no longer unread.
// It answers how many threads it dismissed, 0 or 1: a row it updated that was already dismissed
// (a reply sent from the Dismissed view) was not in the Inbox, so it is not counted. The count
// reads the row as the statement's snapshot holds it, from before the update, and that snapshot
// is current: the write holds the thread's owner lock, which a dismissal of the thread takes too.
const ownReplyDismissal = `
	with dismissed as (
		update user_threads set dismissed_at = $3
		where login = $1 and thread_id = $2 and replied_at is not null and not unread
		returning thread_id
	)
	select count(*) from dismissed d
	join user_threads prior on prior.login = $1 and prior.thread_id = d.thread_id
	where prior.dismissed_at is null`

// queueOwnReplyDismissal queues ownReplyDismissal of login's thread on b, as what, and notes on
// ctx's request line how many threads it dismissed, 0 or 1 (accesslog.NoteInboxDismissed). The
// count is noted as the write phase runs, before the commit: a transaction that then fails
// answers outside 2xx, and the line writes no Inbox field for it. A keyed replay answers from its
// stored response and runs no handler, so its line names no count: it dismissed nothing.
func queueOwnReplyDismissal(ctx context.Context, b *store.WriteBatch, what, login, thread string, at time.Time) {
	b.Queue(what, ownReplyDismissal, login, thread, at).QueryRow(func(row pgx.Row) error {
		var dismissed int64
		if err := row.Scan(&dismissed); err != nil {
			return err
		}
		accesslog.NoteInboxDismissed(ctx, int(dismissed))
		return nil
	})
}

const ownAgentDismissalLockRoot = `select 1 from messages where id = $1 for update`

// Run in its own statement after the root lock, with a fresh snapshot. A session reply
// that held the root first is visible here; a later session reply clears the mark.
// The Inbox's own root filter and row facts require a one-off thread with a session
// reply and supply its unread replies, so no session-wide read mark needs to move.
// It answers how many roots it dismissed, 0 or 1: the replies it marks read are rows of
// user_agent_reply_read, a thread's unread replies and not threads, so they are not counted, and
// a root that already carried a mark (a reply sent from the Dismissed view) was not in the Inbox,
// so it is not counted either. The count reads the marks as the statement's snapshot holds them,
// from before the upsert, and that snapshot is current: the write holds the root's lock and the
// person's marks lock (lockPersonMarks), which a dismissal of the thread takes too.
var ownAgentDismissal = myAgentMarks + `
	roots as (
		select m.id as root_id from messages m
		where m.id = $4 and ` + myAgentRootFilter("m") + `
	), eligible as materialized (
		select r.root_id, agent.session_id, agent.unread_reply_ids` + myAgentRootsWithFacts + `
	), marked as (
		insert into user_agent_thread_dismissed (login, message_id, dismissed_at)
		select $1, root_id, $5::timestamptz from eligible
		on conflict (login, message_id) do update set dismissed_at = excluded.dismissed_at
		returning message_id
	), read_replies as (
		insert into user_agent_reply_read (login, session_id, reply_id)
		select $1, e.session_id, unread.reply_id
		from marked m join eligible e on e.root_id = m.message_id
		cross join lateral unnest(e.unread_reply_ids::uuid[]) as unread(reply_id)
		order by unread.reply_id
		on conflict do nothing
	)
	select count(*) from marked m
	where not exists (
		select 1 from user_agent_thread_dismissed d where d.login = $1 and d.message_id = m.message_id
	)`

// queueOwnAgentDismissal queues ownAgentDismissal of the Agent thread root that login (whose
// actor id is actorID) replied under at at, and notes on ctx's request line how many threads it
// dismissed, 0 or 1, as queueOwnReplyDismissal does.
func queueOwnAgentDismissal(ctx context.Context, b *store.WriteBatch, login, actorID, root string, at time.Time) {
	b.Queue("dismiss the writer's Agent thread", ownAgentDismissal, login, actorID, nil, root, at).QueryRow(func(row pgx.Row) error {
		var dismissed int64
		if err := row.Scan(&dismissed); err != nil {
			return err
		}
		accesslog.NoteInboxDismissed(ctx, int(dismissed))
		return nil
	})
}
