package core

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// UnreadDirectRepliesCTE is the relation unread_direct_replies: the replies in a person's conversations
// with agents that they have not read. viewer binds who asks, and leaves out a conversation that they do
// not find (inboxsql.SeenConversations) and a reply that they may not read (inboxsql.ReplyRead); a
// statement of a person who sees every row names none. The rules are asked of the unread replies alone:
// beside the test of the marks, they have Postgres expect one reply and compare each with every mark.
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
		select id as root_id, substr(target, length('session:') + 1) as session_id
		from messages
		where issue_key is null and in_reply_to is null and target like 'session:%'
		  and author->>'kind' = 'user' and lower(author->>'id') = $1
		  and ($3::text is null or target = 'session:' || $3::text)
	),
	direct_thread as (
		select m.id, m.author, m.created_at, direct_roots.root_id, direct_roots.session_id
		from messages m join direct_roots on m.in_reply_to = direct_roots.root_id
		union all
		select m.id, m.author, m.created_at, direct_thread.root_id, direct_thread.session_id
		from direct_thread
		join lateral (
			select id, author, created_at from messages where in_reply_to = direct_thread.id offset 0
		) m on true
	),
	-- $1 (canonical) keys user_agent_read and $2 (raw) keys user_agent_state: the deliberate
	-- asymmetry between 0048's convention and 0033's, which nothing here is free to swap. Swapping
	-- them is caught by TestAViewersRepliesCountAndClearWhateverTheCasingOfTheirLogin alone.
	-- That the Clear write stays raw is held by TestClearIsKeyedOnTheRawActorID; why it stays raw
	-- is held by neither that test nor any other, because canonicalising the write and this read
	-- together is self-consistent and green. The reason is the deploy: a Dispatch image predating
	-- user_agent_read wrote cleared_before under the raw actor id and must still read it back
	-- across a rolling deploy, which is rehearsed rather than tested (LEGION-301, #1533).
	direct_marks as (
		select coalesce(marked.session_id, cleared.session_id) as session_id,
		       marked.read_through, cleared.cleared_before,
		       greatest(marked.read_through, cleared.cleared_before) as at
		from (
			select session_id, read_through from user_agent_read
			where login = $1 and ($3::text is null or session_id = $3::text)
		) marked
		full join (
			select session_id, cleared_before from user_agent_state
			where login = $2 and ($3::text is null or session_id = $3::text)
		) cleared on cleared.session_id = marked.session_id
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
