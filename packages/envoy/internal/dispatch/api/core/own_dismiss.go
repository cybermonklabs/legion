package core

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func DirectPersonLogin(actor model.Actor) string {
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

func ownAgentReplyLogin(direct *DirectPost, actor model.Actor, root *model.Comment) string {
	if direct == nil || root == nil || root.Author.Kind != "user" {
		return ""
	}
	login := DirectPersonLogin(actor)
	if login == "" || login != model.CanonicalLogin(root.Author.ID) {
		return ""
	}
	return login
}

const ownAgentReplyLockRoot = `select 1 from comments where id = $1 for update`

const ownMessageMarkPrior = `select read_through from user_threads where login = user_threads_login($1) and thread_id = $2::uuid`

const ownMessageMarkAtStart = `update user_threads set read_through = greatest($3::timestamptz, now()) where login = user_threads_login($1) and thread_id = $2::uuid`

func queueOwnAgentReplyRootLock(b *store.WriteBatch, root string) {
	b.QueueLockWait("lock the Agent thread root", ownAgentReplyLockRoot, root)
}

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
