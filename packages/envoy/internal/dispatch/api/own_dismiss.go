package api

import (
	"fmt"
	"time"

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
// returning (graphstore.MarkArm), so the projection and the store commit together (R9).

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
const ownReplyDismissal = `
	with dismissed as (
		update user_threads set dismissed_at = $3
		where login = $1 and thread_id = $2 and replied_at is not null and not unread
		returning login, dismissed_at as at, thread_id::text as to_id
	),`

// queueOwnReplyDismissal queues ownReplyDismissal of login's row on the thread kind/thread, at the
// write's moment, with the dismissed tuple of the row it changed, made by who.
func queueOwnReplyDismissal(b *store.WriteBatch, login, kind, thread string, at time.Time, who model.Actor) error {
	mark, params, err := graphstore.MarkArm(4, "dismissed", graphstore.TupleDismissed, kind, who, graphstore.LatestEvent)
	if err != nil {
		return fmt.Errorf("record %s's dismissal of %s/%s: %w", login, kind, thread, err)
	}
	b.Queue("dismiss the writer's Reply thread", ownReplyDismissal+`
	`+mark+`
	select 1`, append([]any{login, thread, at}, params...)...)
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
		returning login, dismissed_at as at, message_id::text as to_id, message_id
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
// tuple of each reply it marked read.
func queueOwnAgentDismissal(b *store.WriteBatch, login string, actor model.Actor, root string, at time.Time) error {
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
	b.Queue("dismiss the writer's Agent thread", ownAgentDismissal+`
	`+dismissed+`,
	`+read+`
	select 1`, append(args, readParams...)...)
	return nil
}
