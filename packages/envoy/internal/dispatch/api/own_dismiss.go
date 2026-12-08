package api

import (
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
const ownReplyDismissal = `
	update user_threads set dismissed_at = $3
	where login = $1 and thread_id = $2 and replied_at is not null and not unread`

// ownAgentDismissalLockRoot locks the root of the Agent thread a person's own reply dismisses,
// before the dismissal reads it (queueOwnAgentDismissalRootLock).
const ownAgentDismissalLockRoot = `select 1 from messages where id = $1 for update`

// queueOwnAgentDismissalRootLock queues ownAgentDismissalLockRoot's lock of root. The wait lifts
// the session's default statement_timeout and keeps any bound the transaction set of its own
// (store.WriteBatch.QueueLockWait): a session reply ahead holds the root for key share through
// its whole transaction.
func queueOwnAgentDismissalRootLock(b *store.WriteBatch, root string) {
	b.QueueLockWait("lock the Agent thread root", ownAgentDismissalLockRoot, root)
}

// Run in its own statement after the root lock, with a fresh snapshot. A session reply
// that held the root first is visible here; a later session reply clears the mark.
// The Inbox's own root filter and row facts require a one-off thread with a session
// reply and supply its unread replies, so no session-wide read mark needs to move.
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
	)
	insert into user_agent_reply_read (login, session_id, reply_id)
	select $1, e.session_id, unread.reply_id
	from marked m join eligible e on e.root_id = m.message_id
	cross join lateral unnest(e.unread_reply_ids::uuid[]) as unread(reply_id)
	order by unread.reply_id
	on conflict do nothing`
