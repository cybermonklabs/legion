package inbox

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
)

type UserAgentState struct {
	ClearedBefore *string `json:"cleared_before,omitempty"`
	ReadThrough   *string `json:"read_through,omitempty"`
	UnreadReplies int     `json:"unread_replies"`
	PinnedAt      *string `json:"pinned_at,omitempty"`
}

type UserAgentStates map[string]UserAgentState

type agentReads struct{ open, marked, seen string }

var (
	pageOfAgents = agentReads{
		open:   agentPageQuery("", ""),
		marked: agentPageQuery("$5", ""),
		seen:   agentPageQuery("$5", ` where `+access.SessionClauseAmongAsked("held.session_id", "$5")),
	}
	everyAgent = agentReads{
		open:   everyAgentQuery("", ""),
		marked: everyAgentQuery("$2", ""),
		seen: everyAgentQuery("$2", `
	having `+access.SessionClauseAmongAsked("part.session_id", "$2")),
	}
)

const (
	agentRoot = `root.direct_session_id is not null and root.reply_to is null
			  and root.author->>'kind' = 'user' and lower(root.author->>'id') = $1`
	agentBatch = `64`
)

func unlistedReplies(replies string) string {
	return `with reply as materialized (` + replies + `)
		select session_id, root_id, id, author, created_at from reply
		where id not in (select reply_id from user_agent_reply_read where login = $1 and reply_id = any(array(select id from reply)))`
}

func repliesUnreadInTheirConversation(replies string) string {
	return `select reply.* from ` + replies + ` reply full join (
			select asked.root_id, mark.read_through, mark.dismissed_at from (select distinct root_id from ` + replies + `) asked cross join lateral (
				select held.read_through, held.dismissed_at from user_threads held
				where held.login = $1 and held.thread_id = asked.root_id and held.agent_session_id is not null offset 0) mark
		) held on held.root_id = reply.root_id
		where (held.read_through >= reply.created_at) is not true
		  and (held.dismissed_at is null or ` + inboxsql.ReplyLeftOut("reply") + `)`
}

func answersToOwnPosts(agents string) string {
	return `
			select reply.direct_session_id as session_id, reply.reply_to as root_id, reply.id, reply.author, reply.created_at from comments reply
			where reply.author->>'kind' = 'session' and reply.reply_to = any(array(
				select root.id from comments root
				where ` + agentRoot + ` and root.direct_session_id = any(array(
					` + agents + `))))`
}

func answersAfterMark(marks string) string {
	return `
			select mark.session_id, reply.root_id, reply.id, reply.author, reply.created_at from ` + marks + ` mark cross join lateral (
				select reply.reply_to as root_id, reply.id, reply.author, reply.created_at from comments reply
				where reply.direct_session_id = mark.session_id and reply.created_at > mark.at
				  and reply.reply_to is not null and reply.author->>'kind' = 'session'
				offset 0) reply
			where mark.written_to and mark.at is not null`
}

func writtenToInSteps(first string) string {
	return `
	-- The agents that the person wrote to, from batches of comments_direct_roots that each start after the last agent of the one
	-- before. A distinct read of the index passes over every conversation they have.
	step as (
		select (select array_agg(distinct batch.session_id order by batch.session_id) from (
			select root.direct_session_id as session_id from comments root
			where ` + first + agentRoot + `
			order by root.direct_session_id limit ` + agentBatch + `) batch) as agents
		union all
		select (select array_agg(distinct batch.session_id order by batch.session_id) from (
			select root.direct_session_id as session_id from comments root
			where ` + agentRoot + ` and root.direct_session_id > step.agents[cardinality(step.agents)]
			order by root.direct_session_id limit ` + agentBatch + `) batch)
		from step where step.agents is not null
	)`
}

func inOwnConversations(replies, firstPosts, viewer string) string {
	conversation, reply := "", ""
	if viewer != "" {
		conversation = ` and ` + access.ConversationClauseAmongAsked("root", viewer)
		reply = ` and ` + inboxsql.ReplyRead("unread", "unread.session_id", viewer)
	}
	return `
		select unread.* from ` + replies + ` unread
		where (root_id in (select id from ` + firstPosts + ` root where ` + agentRoot + conversation + `)) is true` + reply
}

func countedWithoutMark(marks, viewer string) string {
	counted := `
	-- The person's row of a conversation is looked up once, and only in their own conversations: after a mark, a reply to another
	-- person is left out before it. Postgres expects one reply here and would run a left join as a loop that looks for each. It
	-- cannot run a full join as a loop, and each row that the lookup gives has a reply.
	unlisted_without_mark as materialized (` + unlistedReplies(answersToOwnPosts(`select session_id from written_to except `+marks)) + `
	),
	unread_without_mark as materialized (` + repliesUnreadInTheirConversation("unlisted_without_mark") + `),`
	if viewer == "" {
		return counted + `
	counted_without_mark as materialized (select session_id from unread_without_mark)`
	}
	return counted + `
	first_post_without_mark as materialized (` + access.FirstPostsSQL(`select root_id from unread_without_mark`) + `),
	` + access.AskedSessions(`select session_id from written_to union all select session_id from marked
		union all `+access.FirstPostSessions("first_post_without_mark"), viewer) + `,
	counted_without_mark as materialized (` + inOwnConversations("unread_without_mark", "first_post_without_mark", viewer) + `
	)`
}

func countedAmong(name, replies, viewer string) string {
	return `
	unlisted_` + name + ` as materialized (` + unlistedReplies(replies) + `
	),
	first_post_` + name + ` as materialized (` + access.FirstPostsSQL(`select root_id from unlisted_`+name) + `),
	own_` + name + ` as materialized (` + inOwnConversations("unlisted_"+name, "first_post_"+name, viewer) + `
	),
	counted_` + name + ` as materialized (` + repliesUnreadInTheirConversation("own_"+name) + `)`
}

func agentPageQuery(viewer, listed string) string {
	return `
	with recursive` + writtenToInSteps(`$2::text[] is null and `) + `,
	written_to as materialized (
		select unnest(agents) as session_id from step
		union
		select named.session_id from unnest($2::text[]) named(session_id)
		where exists (select from comments root where ` + agentRoot + ` and root.direct_session_id = named.session_id offset 0)
	),
	-- The index tells which agents the person marked. What a mark holds stands in the row alone, and a page takes the rows of its
	-- own agents alone.
	marked as materialized (
		select session_id from user_agents where login = $1 and ($2::text[] is null or session_id = any($2::text[]))
	),
	-- The replies of an agent without a mark are read from the person's own first posts, and those of another from the time of the
	-- mark on: without a start, the read is of every post that anybody exchanged with the agent. An "in" or "not in" a list that
	-- Postgres expects to be too long to hash goes through the whole list for each agent, hence "except" and in_cut.` + countedWithoutMark(`select session_id from marked`, viewer) + `,
	listed as materialized (
		select session_id from (select * from marked union select session_id from counted_without_mark) held` + listed + `
	),
	cut as materialized (select session_id from listed order by session_id collate "C" limit $3 offset $4),
	page as materialized (
		select session_id, max(cleared_before) as cleared_before, max(read_through) as read_through, max(pinned_at) as pinned_at,
		       greatest(max(cleared_before), max(read_through)) as at, session_id in (select session_id from written_to) as written_to
		from (
			select session_id, null::timestamptz as cleared_before, null::timestamptz as read_through, null::timestamptz as pinned_at, true as in_cut from cut
			union all
			select session_id, cleared_before, read_through, pinned_at, false from user_agents
			where login = $1 and session_id = any(array(select session_id from cut))
		) mark group by session_id having bool_or(in_cut)
	),
	-- Only the row tells that an agent is pinned and was never read or cleared.` + countedAmong("on_page", answersAfterMark("page")+`
			union all`+answersToOwnPosts(`select session_id from page where written_to and at is null and pinned_at is not null`), viewer) + `
	-- Postgres can only guess how many rows each of these relations holds, and where it guesses few, it joins two of them by a
	-- loop over both. So they are grouped here, and "is true" above keeps the look for a first post from becoming a join.
	select (select count(*)::int from listed), session_id, cleared_before, read_through, pinned_at, unread
	from (select) one left join (
		select session_id, max(cleared_before) as cleared_before, max(read_through) as read_through, max(pinned_at) as pinned_at,
		       count(*) filter (where not on_page)::int as unread
		from (
			select session_id, cleared_before, read_through, pinned_at, true as on_page from page
			union all
			select session_id, null, null, null, false from counted_without_mark
			union all
			select session_id, null, null, null, false from counted_on_page
		) part group by session_id having bool_or(on_page)
	) agent on true
	order by session_id collate "C"`
}

func everyAgentQuery(viewer, seen string) string {
	return `
	with recursive` + writtenToInSteps("") + `,
	written_to as materialized (select unnest(agents) as session_id from step),
	marked as materialized (
		select session_id, cleared_before, read_through, pinned_at, greatest(cleared_before, read_through) as at,
		       session_id in (select session_id from written_to) as written_to
		from user_agents where login = $1
	),` + countedWithoutMark(`select session_id from marked where at is not null`, viewer) + `,` +
		countedAmong("after_mark", answersAfterMark("marked"), viewer) + `
	-- Grouped and not joined, for the reason that agentPageQuery gives.
	select session_id, max(cleared_before), max(read_through), max(pinned_at), count(*) filter (where unread)::int
	from (
		select session_id, cleared_before, read_through, pinned_at, false as unread from marked
		union all
		select session_id, null, null, null, true from counted_without_mark
		union all
		select session_id, null, null, null, true from counted_after_mark
	) part group by session_id` + seen
}

type agentState struct {
	session string
	state   UserAgentState
}

// LoadUserAgentStates reads what a person has on each agent: their marks and their pin, which one at their own sign-in
// keeps on an agent that they may not see, and how many of its replies they have not read, with none that they may not
// read. An agent without a mark or a pin is there while it has such a reply. A sessionID asks for one agent.
func (s *Server) LoadUserAgentStates(ctx context.Context, login string, sessionID *string) (UserAgentStates, error) {
	states := UserAgentStates{}
	if sessionID != nil {
		named, _, err := s.agentStates(ctx, login, []string{*sessionID}, 1, 0)
		if err != nil {
			return nil, err
		}
		for _, agent := range named {
			states[agent.session] = agent.state
		}
		return states, nil
	}
	rows, err := s.readAgents(ctx, everyAgent, login)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		agent, err := scanAgentState(rows)
		if err != nil {
			return nil, fmt.Errorf("read a person's agents: %w", err)
		}
		states[agent.session] = agent.state
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read a person's agents: %w", err)
	}
	return states, nil
}

func (s *Server) agentStates(ctx context.Context, login string, sessions []string, limit, offset int) ([]agentState, int, error) {
	rows, err := s.readAgents(ctx, pageOfAgents, login, sessions, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	states, total, err := core.CollectPage(rows, scanAgentState)
	if err != nil {
		return nil, 0, fmt.Errorf("read a person's agents: %w", err)
	}
	return states, total, nil
}

func (s *Server) readAgents(ctx context.Context, read agentReads, login string, args ...any) (pgx.Rows, error) {
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return nil, err
	}
	statement, args := read.open, append([]any{model.CanonicalLogin(login)}, args...)
	if !access.SeesEveryRow(viewer) {
		statement, args = read.seen, append(args, access.VisibilityArgument(viewer))
		if core.CallerAtOwnSignIn(ctx) {
			statement = read.marked
		}
	}
	rows, err := s.Deps.Store.Pool.Query(ctx, statement, args...)
	if err != nil {
		return nil, fmt.Errorf("read a person's agents: %w", err)
	}
	return rows, nil
}

func scanAgentState(row pgx.CollectableRow) (agentState, error) {
	var agent agentState
	var clearedBefore, readThrough, pinnedAt *time.Time
	if err := row.Scan(&agent.session, &clearedBefore, &readThrough, &pinnedAt, &agent.state.UnreadReplies); err != nil {
		return agentState{}, err
	}
	agent.state.ClearedBefore = apiform.TimestampPtr(clearedBefore)
	agent.state.ReadThrough = apiform.TimestampPtr(readThrough)
	agent.state.PinnedAt = apiform.TimestampPtr(pinnedAt)
	return agent, nil
}
