package api

import (
	apiinbox "github.com/sjawhar/envoy/internal/dispatch/api/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
)

var (
	inboxMuteAgentByID = apiinbox.InboxAgentRootsQuery(inboxsql.MyAgentMarks+`
		roots as (
			select m.id as root_id from messages m
			where `+inboxsql.MyAgentRootFilter("m")+`
		)`, apiinbox.InboxAgentUnreadReplies, apiinbox.InboxDismissNamedRoots)
)

var inboxMuteThreads = `
	update user_threads t
	set dismissed_at = coalesce(t.dismissed_at, least($2::text::timestamptz, now())),
	    read_through = greatest(t.read_through, t.replied_at, now()),
	    muted = true
	from unnest($3::uuid[], $4::bigint[]) as seen(thread_id, version)
	join user_threads prior on prior.login = $1 and prior.thread_id = seen.thread_id
	where t.login = $1 and t.thread_id = seen.thread_id and not t.muted and t.version = seen.version
	  and (t.replied_at is not null or t.dismissed_at is not null)
	  and ` + inboxsql.ReplyIsNotOpenAskFor("t.thread_id", "$1") + `
	returning t.project_key, prior.dismissed_at is null`

const (
	inboxMuteAgentThreads = `
	insert into user_agent_thread_dismissed (login, message_id, dismissed_at, muted)
	select $1, named.root, least($2::text::timestamptz, now()), true
	from unnest($3::uuid[]) with ordinality as named(root, position)
	order by named.position
	on conflict (login, message_id) do update set muted = true
	  where not user_agent_thread_dismissed.muted
	returning message_id::text, xmax = 0 as inserted`
)

func inboxMutePlan() apiinbox.InboxDismissPlan {
	return apiinbox.InboxDismissPlan{
		AgentByID:        inboxMuteAgentByID,
		MarkThreads:      inboxMuteThreads,
		MarkAgentThreads: inboxMuteAgentThreads,
	}
}
