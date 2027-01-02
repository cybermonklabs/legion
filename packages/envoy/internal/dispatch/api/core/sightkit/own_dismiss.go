package sightkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var OwnMessageMarkPrior = `select read_through from user_threads where login = user_threads_login($1) and thread_id = $2::uuid and ` + store.ProjectThreadPartSQL("user_threads")

var OwnMessageMarkAtStart = `update user_threads set read_through = greatest($3::timestamptz, now()) where login = user_threads_login($1) and thread_id = $2::uuid and ` + store.ProjectThreadPartSQL("user_threads")

func OwnAgentReplyMarks(viewer string) string {
	return inboxsql.MyAgentMarks + `
	roots as (
		select c.id as root_id, held.read_through from comments c
		left join user_threads held on held.login = $1 and held.thread_id = c.id and held.agent_session_id is not null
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
