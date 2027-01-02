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

var (
	everyAgentState   = agentStatesQuery("", "")
	markedAgentStates = agentStatesQuery("$6", "")
	seenAgentStates   = agentStatesQuery("$6", ` where `+access.SessionClauseAmongAsked("held.session_id", "$6"))
)

const (
	agentRoot = `root.direct_session_id is not null and root.reply_to is null
			  and root.author->>'kind' = 'user' and lower(root.author->>'id') = $1`
	agentAsked = `($3::text[] is null or session_id = any($3::text[]))`
	agentBatch = `64`

	agentsWhole = `$3::text[] is null and $4::int is null`
)

func unreadReplies(replies string) string {
	return `with reply as materialized (` + replies + `)
		select session_id, root_id, id, author from reply
		where id not in (select reply_id from user_agent_reply_read where login = $1 and reply_id = any(array(select id from reply)))`
}

func marksOfPage(marks string) string {
	return `
			select ` + marks + ` and ` + agentsWhole + `
			union all
			select ` + marks + ` and not (` + agentsWhole + `) and session_id = any(array(select session_id from cut))`
}

func agentStatesQuery(viewer, listed string) string {
	conversation, reply := "", ""
	counted := func(unread, firstPost string) string {
		return `select session_id from ` + unread + ` unread
		where (root_id in (select id from ` + firstPost + ` root where ` + agentRoot + conversation + `)) is true` + reply
	}
	countedWithoutMark := `
	counted_without_mark as materialized (select session_id from unread_without_mark)`
	if viewer != "" {
		conversation = ` and ` + access.ConversationClauseAmongAsked("root", viewer)
		reply = ` and ` + inboxsql.ReplyRead("unread", "unread.session_id", viewer)
		countedWithoutMark = `
	first_post_without_mark as materialized (` + access.FirstPostsSQL(`select root_id from unread_without_mark`) + `),
	` + access.AskedSessions(`select * from written_to union all select * from marked union all select * from pinned
		union all `+access.FirstPostSessions("first_post_without_mark"), viewer) + `,
	counted_without_mark as materialized (
		` + counted("unread_without_mark", "first_post_without_mark") + `
	)`
	}
	return `
	with recursive
	-- The agents that the person wrote to, from batches of comments_direct_roots that each start after the last agent of the one
	-- before. A distinct read of the index passes over every conversation they have.
	step as (
		select (select array_agg(distinct batch.session_id order by batch.session_id) from (
			select root.direct_session_id as session_id from comments root
			where $3::text[] is null and ` + agentRoot + `
			order by root.direct_session_id limit ` + agentBatch + `) batch) as agents
		union all
		select (select array_agg(distinct batch.session_id order by batch.session_id) from (
			select root.direct_session_id as session_id from comments root
			where ` + agentRoot + ` and root.direct_session_id > step.agents[cardinality(step.agents)]
			order by root.direct_session_id limit ` + agentBatch + `) batch)
		from step where step.agents is not null
	),
	written_to as materialized (
		select unnest(agents) as session_id from step
		union
		select named.session_id from unnest($3::text[]) named(session_id)
		where exists (select from comments root where ` + agentRoot + ` and root.direct_session_id = named.session_id offset 0)
	),
	-- $1, the canonical login, keys user_agent_read, and $2, the login as typed, keys
	-- user_agent_state. A build from before user_agent_read reads and writes its key as typed.
	marked as materialized (
		select session_id from user_agent_read where login = $1 and ` + agentAsked + `
		union
		select session_id from user_agent_state where login = $2 and ` + agentAsked + `
	),
	pinned as materialized (select session_id from user_agent_pin where login = $1 and ` + agentAsked + `),
	-- The replies of an agent without a mark are read from the person's own first posts, and those of an agent with one from
	-- the mark on: without a start, the read is of every post that anybody exchanged with the agent. An "in" or "not in" a list
	-- that Postgres expects to be too long to hash goes through the whole list for each agent, hence "except" and in_cut.
	unread_without_mark as materialized (` + unreadReplies(`
			select reply.direct_session_id as session_id, reply.reply_to as root_id, reply.id, reply.author from comments reply
			where reply.author->>'kind' = 'session' and reply.reply_to = any(array(
				select root.id from comments root
				where `+agentRoot+` and root.direct_session_id = any(array(
					select session_id from written_to except select session_id from marked))))`) + `
	),` + countedWithoutMark + `,
	listed as materialized (
		select session_id from (select * from marked union select * from pinned union select * from counted_without_mark) held` + listed + `
	),
	cut as materialized (select session_id from listed order by session_id collate "C" limit $4 offset $5),
	-- The marks of a page are looked up by its agents. To look up each of a person's thousands takes longer than to read them all.
	page as materialized (
		select session_id, max(cleared_before) as cleared_before, max(read_through) as read_through, max(pinned_at) as pinned_at,
		       greatest(max(cleared_before), max(read_through)) as at, session_id in (select session_id from written_to) as written_to
		from (
			select session_id, null::timestamptz as cleared_before, null::timestamptz as read_through, null::timestamptz as pinned_at, true as in_cut from cut
			union all ` + marksOfPage(`session_id, cleared_before, null, null, false from user_agent_state where login = $2`) + `
			union all ` + marksOfPage(`session_id, null, read_through, null, false from user_agent_read where login = $1`) + `
			union all ` + marksOfPage(`session_id, null, null, pinned_at, false from user_agent_pin where login = $1`) + `
		) mark group by session_id having bool_or(in_cut)
	),
	unread_after_mark as materialized (` + unreadReplies(`
			select page.session_id, reply.root_id, reply.id, reply.author from page cross join lateral (
				select reply.reply_to as root_id, reply.id, reply.author from comments reply
				where reply.direct_session_id = page.session_id and reply.created_at > page.at
				  and reply.reply_to is not null and reply.author->>'kind' = 'session'
				offset 0) reply
			where page.written_to and page.at is not null`) + `
	),
	first_post_after_mark as materialized (` + access.FirstPostsSQL(`select root_id from unread_after_mark`) + `),
	counted_after_mark as materialized (
		` + counted("unread_after_mark", "first_post_after_mark") + `
	)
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
			select session_id, null, null, null, false from counted_after_mark
		) part group by session_id having bool_or(on_page)
	) agent on true
	order by session_id collate "C"`
}

type agentState struct {
	session string
	state   UserAgentState
}

// LoadUserAgentStates reads what a person has on each agent: their marks and their pin, which one at their own sign-in
// keeps on an agent that they may not see, and how many of its replies they have not read, with none that they may not
// read. An agent without a mark or a pin is there while it has such a reply. A sessionID asks for one agent.
func (s *Server) LoadUserAgentStates(ctx context.Context, login string, sessionID *string) (UserAgentStates, error) {
	var sessions []string
	if sessionID != nil {
		sessions = []string{*sessionID}
	}
	held, _, err := s.agentStates(ctx, login, sessions, nil, 0)
	if err != nil {
		return nil, err
	}
	states := make(UserAgentStates, len(held))
	for _, agent := range held {
		states[agent.session] = agent.state
	}
	return states, nil
}

func (s *Server) agentStates(ctx context.Context, login string, sessions []string, limit *int, offset int) ([]agentState, int, error) {
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return nil, 0, err
	}
	statement, args := everyAgentState, []any{model.CanonicalLogin(login), login, sessions, limit, offset}
	if !access.SeesEveryRow(viewer) {
		statement, args = seenAgentStates, append(args, access.VisibilityArgument(viewer))
		if core.CallerAtOwnSignIn(ctx) {
			statement = markedAgentStates
		}
	}
	rows, err := s.Deps.Store.Pool.Query(ctx, statement, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("read a person's agents: %w", err)
	}
	states, total, err := core.CollectPage(rows, scanAgentState)
	if err != nil {
		return nil, 0, fmt.Errorf("read a person's agents: %w", err)
	}
	return states, total, nil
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
