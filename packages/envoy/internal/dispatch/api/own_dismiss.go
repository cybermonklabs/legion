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

func directPersonLogin(actor model.Actor) string {
	if actor.Kind != "user" || actor.Act != nil {
		return ""
	}
	return model.CanonicalLogin(actor.ID)
}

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

// ownAgentReplyLockRoot makes a session's reply and a write that cites the root wait until this reply ends. That closes no
// circle of locks: a direct message cites nothing, and its event takes no owner lock.
const ownAgentReplyLockRoot = `select 1 from messages where id = $1 for update`

func queueOwnAgentReplyRootLock(b *store.WriteBatch, root string) {
	b.QueueLockWait("lock the Agent thread root", ownAgentReplyLockRoot, root)
}

var ownAgentReplyMarksRead = inboxsql.MyAgentMarks + `
	roots as (
		select m.id as root_id from (
			select id, issue_key, in_reply_to, target, author, body from messages where id = $4 offset 0
		) m
		where ` + inboxsql.MyAgentRootFilter("m") + `
	), eligible as materialized (
		select r.root_id, agent.session_id, agent.unread_reply_ids` + inboxsql.MyAgentRootsWithFacts + `
	)
	insert into user_agent_reply_read (login, session_id, reply_id)
	select $1, e.session_id, unread.reply_id
	from eligible e
	cross join lateral unnest(e.unread_reply_ids::uuid[]) as unread(reply_id)
	order by unread.reply_id
	on conflict do nothing`
