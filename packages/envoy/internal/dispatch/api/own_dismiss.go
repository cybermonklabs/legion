package api

import (
	"context"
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

// A person's own answer to an ask - through the answer route or as an approval review on the
// document - and their own decline of it take the ask's thread out of their Inbox (closeAskTx).
// Their own reply never does: a comment, a reply in a thread, an issue message or a reply under an
// Agent row leaves the thread where it is, read. A write by somebody else brings a dismissed
// thread back, unread, and the person's own write leaves it dismissed (migration 20261105093501).
//
// ownReplyDismissal dismisses the person's Reply row of the ask's thread at $3, the moment of the
// close: the answer's own `at` or the decline's, each the close transaction's now()
// (answerTransition, recordDecline). Queue it after the close's row write, under the ask's owner
// lock. An answer's user_threads trigger has moved the answerer's read mark to that time
// (migration 0096); a decline writes no answer, so the statement moves the read mark itself, as a
// Dismiss does, to the transaction's now(). That now() is the time the close's transaction began,
// before it waited for the lock. Every writer of the ask's thread takes that lock first, so no
// other write commits between this statement and the close's commit, and a reply that waited for
// the close clears the dismissal in its own trigger. A reply that committed while the close waited
// is in this statement's snapshot, which is taken after the lock was granted. Its time is the
// moment its insert ran (migration 0065), which can be before or after the close's now(). A reply
// stamped at or before the read mark this statement writes, greatest(read_through, now()), is
// marked read and dismissed with the thread. One stamped later keeps the thread in the Inbox,
// unread, and the statement dismisses nothing.
// It answers how many threads it dismissed, 0 or 1: a row it updated that was already dismissed
// (a close sent from the Dismissed view) was not in the Inbox, so it is not counted. The count
// reads the row as the statement's snapshot holds it, from before the update, and that snapshot
// is current: the close took the thread's owner lock exclusively before this statement, and a
// dismissal or a restore of the thread holds that lock until it commits (lockInboxReadOwners,
// lockMarkThreads), so a restore of the row either committed before this statement started or
// waits for this write to end.
const ownReplyDismissal = `
	with dismissed as (
		update user_threads set dismissed_at = $3, read_through = greatest(read_through, now())
		where login = $1 and thread_id = $2 and replied_at is not null
		  and replied_at <= greatest(read_through, now())
		returning thread_id
	)
	select count(*) from dismissed d
	join user_threads prior on prior.login = $1 and prior.thread_id = d.thread_id
	where prior.dismissed_at is null`

// queueOwnReplyDismissal queues ownReplyDismissal of login's thread on b, dated at, and notes how
// many threads it dismissed, 0 or 1, on ctx's request line (accesslog.NoteInboxDismissed) as the
// write phase runs, before the commit: a transaction that then fails answers outside 2xx, and the
// line writes no Inbox field for it.
func queueOwnReplyDismissal(ctx context.Context, b *store.WriteBatch, login, thread string, at time.Time) {
	b.Queue("dismiss the writer's Reply thread", ownReplyDismissal, login, thread, at).QueryRow(func(row pgx.Row) error {
		var dismissed int64
		if err := row.Scan(&dismissed); err != nil {
			return err
		}
		accesslog.NoteInboxDismissed(ctx, int(dismissed))
		return nil
	})
}

// ownAgentReplyLogin is the login whose Agent row a direct post marks read (ownAgentReplyMarksRead):
// the person who writes it, acting for themselves, in reply to the conversation they began, root
// being the head of its thread. It is "" for every other write, which marks nothing: a comment
// that is no direct post, a conversation's first post, a post an agent writes for the person.
func ownAgentReplyLogin(direct *directPost, actor model.Actor, root *model.Comment) string {
	if direct == nil || root == nil || root.Author.Kind != "user" {
		return ""
	}
	login := directPersonLogin(actor)
	if login == "" || login != model.CanonicalLogin(root.Author.ID) {
		return ""
	}
	return login
}

// ownAgentReplyLockRoot takes the root of the Agent thread a person replies under, `for update`,
// in the reply's write phase before its row (writeComment), so a session's reply that took the
// root first - the `for key share` of migration 20261221163012's trigger - is in the snapshot of
// ownAgentReplyMarksRead, which runs after the row, and a later one waits and stays unread.
const ownAgentReplyLockRoot = `select 1 from comments where id = $1 for update`

// ownMessageMarkPrior reads the read mark that a message route's person author ($1, an actor id)
// holds on the thread ($2) its post goes in, before the post's row is written, for
// ownMessageMarkAtStart. Every writer of that row takes the thread's owner lock, which the post's
// write holds, so the mark read here is the one the row's trigger then raises.
const ownMessageMarkPrior = `select read_through from user_threads where login = user_threads_login($1) and thread_id = $2::uuid`

// ownMessageMarkAtStart sets that author's read mark to the later of the mark before the post ($3)
// and the write's transaction start, after the row's trigger moved it to the row's created_at, the
// clock at the insert (0065). A message route's post keeps the mark a message's write gave its
// author, the message's own time, its transaction start (user_threads_record, migration
// 20261105093501), so a reply another person committed while that write waited for the owner
// lock stays unread for the author, who never saw it. A plain comment keeps the insert clock.
const ownMessageMarkAtStart = `update user_threads set read_through = greatest($3::timestamptz, now()) where login = user_threads_login($1) and thread_id = $2::uuid`

// ownAgentReplyMarksRead marks read, by id, the session's unread replies under the Agent thread
// root ($4) the person ($1, actor id $2) replied under, so their row stays in the Inbox, drawn
// read; it dismisses nothing. Run in its own statement after the root lock, with a fresh
// snapshot: a session reply that held the root first is visible here and is marked read, and a
// later one stays unread. The Inbox's own root filter and row facts require a direct thread with
// a session reply and supply its unread replies, so no session-wide read mark needs to move.
var ownAgentReplyMarksRead = inboxsql.MyAgentMarks + `
	roots as (
		select c.id as root_id from comments c
		where c.id = $4 and ` + inboxsql.MyAgentRootFilter("c") + `
	), eligible as materialized (
		select r.root_id, agent.session_id, agent.unread_reply_ids` + inboxsql.MyAgentRootsWithFacts + `
	)
	insert into user_agent_reply_read (login, session_id, reply_id)
	select $1, e.session_id, unread.reply_id
	from eligible e
	cross join lateral unnest(e.unread_reply_ids::uuid[]) as unread(reply_id)
	order by unread.reply_id
	on conflict do nothing`
