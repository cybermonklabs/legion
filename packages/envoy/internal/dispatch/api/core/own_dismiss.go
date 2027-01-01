package core

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/inbox/inboxsql"
)

func OwnAgentReplyMarks(viewer string) string {
	return inboxsql.MyAgentMarks + `
	roots as (
		select m.id as root_id from messages m
		where m.id = $4 and ` + inboxsql.MyAgentRootFilter("m") + `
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
