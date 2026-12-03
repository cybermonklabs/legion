package api

import "github.com/sjawhar/envoy/internal/dispatch/model"

// ownAnswerOrReplyLogin returns the writer of a direct answer or reply. A system write
// made as the person (such as a carried approval), a session, and an agent acting on a
// person's behalf do not dismiss. The statements below decide whether the thread qualifies.
func ownAnswerOrReplyLogin(actor model.Actor, own, answerOrReply bool) string {
	if !own || !answerOrReply || actor.Kind != "user" || actor.Act != nil {
		return ""
	}
	return model.CanonicalLogin(actor.ID)
}

// The owner lock is already held. The preceding write's trigger advanced the writer's
// read mark. Only a row that received a reply from somebody else qualifies, and the
// writer's version must stay where the trigger left it.
const ownReplyDismissal = `
	update user_threads set dismissed_at = $3
	where login = $1 and thread_id = $2 and replied_at is not null`

const ownAgentDismissalLockRoot = `select 1 from messages where id = $1 for update`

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
