package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// UnreadDirectRepliesCTE is the relation unread_direct_replies: the replies in a person's conversations
// with agents that they have not read. viewer binds who asks, and leaves out a conversation that they do
// not find (inboxsql.SeenConversations) and a reply that they may not read (inboxsql.ReplyRead); a
// statement of a person who sees every row names none. The rules are asked of the unread replies alone:
// beside the test of the marks, they have Postgres expect one reply and compare each with every mark.
// $1 and $2 both hold the person's canonical login.
func UnreadDirectRepliesCTE(viewer string) string {
	unread, author, found := "unread_direct_replies", "", ""
	if viewer != "" {
		unread, author, found = "every_unread_direct_reply", ", direct_thread.id, direct_thread.author", `,
	`+inboxsql.SeenConversations(`with roots as (select distinct root_id from every_unread_direct_reply)`, viewer)+`,
	unread_direct_replies as (
		select unread.session_id, unread.root_id, unread.reply_id, unread.created_at
		from every_unread_direct_reply unread join seen_conversations seen on seen.root_id = unread.root_id
		where `+inboxsql.ReplyRead("unread", "unread.session_id", viewer)+`
	)`
	}
	return `
	direct_roots as (
		select id as root_id, direct_session_id as session_id
		from comments
		where direct_session_id is not null and reply_to is null and author->>'kind' = 'user'
		  and lower(author->>'id') = $1
		  and ($3::text is null or direct_session_id = $3::text)
	),
	direct_thread as (
		select c.id, c.author, c.created_at, direct_roots.root_id, direct_roots.session_id
		from comments c join direct_roots on c.reply_to = direct_roots.root_id
	),
	direct_marks as (
		select session_id, greatest(read_through, cleared_before) as at
		from user_agents
		where login = $2 and ($3::text is null or session_id = $3::text) and num_nonnulls(read_through, cleared_before) > 0
	),
	` + unread + ` as (
		select direct_thread.session_id, direct_thread.root_id,
		       direct_thread.id as reply_id, direct_thread.created_at` + author + `
		from direct_thread
		left join direct_marks on direct_marks.session_id = direct_thread.session_id
		where direct_thread.author->>'kind' = 'session'
		  and direct_thread.created_at > coalesce(direct_marks.at, '-infinity'::timestamptz)
		  and not exists (
			select 1 from user_agent_reply_read
			where user_agent_reply_read.login = $1 and user_agent_reply_read.reply_id = direct_thread.id
		  )
	)` + found
}

func UnreadDirectRepliesArgs(actorID string, sessionID *string) []any {
	return []any{model.CanonicalLogin(actorID), actorID, sessionID}
}
