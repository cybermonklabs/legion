package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/threads"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func ownAgentReplyLogin(direct *DirectPost, actor model.Actor, root *model.Comment) string {
	if direct == nil || root == nil || root.Author.Kind != "user" {
		return ""
	}
	login := threads.DirectLogin(actor)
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

var ownAgentReplyMarksRead, seenOwnAgentReplyMarksRead = ownAgentReplyMarks(""), ownAgentReplyMarks("$5")

func ownAgentReplyMarks(viewer string) string {
	return inboxsql.MyAgentMarks + `
	roots as (
		select c.id as root_id from comments c
		where c.id = $4 and ` + inboxsql.MyAgentRootFilter("c") + `
	), eligible as materialized (
		select r.root_id, agent.session_id, agent.unread_reply_ids` + inboxsql.MyAgentRootsWithFacts(viewer) + `
	)
	insert into user_agent_reply_read (login, session_id, reply_id)
	select $1, e.session_id, unread.reply_id
	from eligible e
	cross join lateral unnest(e.unread_reply_ids::uuid[]) as unread(reply_id)
	order by unread.reply_id
	on conflict do nothing`
}
