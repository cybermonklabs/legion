package inbox

import (
	"context"
	"fmt"
	"time"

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
	seenAgentStates   = agentStatesQuery("$6", ` where `+access.PartyClause("array['session:' || held.session_id]", "$6"))
)

const (
	agentRoot = `root.direct_session_id is not null and root.reply_to is null
			  and root.author->>'kind' = 'user' and lower(root.author->>'id') = $1`
	agentReplyUnread = `reply.author->>'kind' = 'session' and not exists (
				select from user_agent_reply_read read
				where read.login = $1 and read.reply_id = reply.id offset 0)`
	agentAsked = `($3::text[] is null or session_id = any($3::text[]))`
)

func unreadFromTheFirstPostOn(session string) string {
	return `(
				select root.id as root_id, reply.id, reply.author from comments root
				cross join lateral (select id, author from comments where reply_to = root.id offset 0) reply
				where ` + agentRoot + ` and root.direct_session_id = ` + session + ` and ` + agentReplyUnread + `
				offset 0)`
}

func agentStatesQuery(viewer, listed string) string {
	found, seen, readable := "", "", ""
	if viewer != "" {
		found = `
				join comments root on root.id = unread.root_id where ` + inboxsql.ReplyFound("root", "unread", viewer)
		seen = `,
	` + inboxsql.SeenConversations(`with roots as (select distinct root_id from unread_reply where root_id is not null)`, viewer)
		readable = ` filter (where root_id in (select root_id from seen_conversations)
			and ` + inboxsql.ReplyRead("unread_reply", "unread_reply.session_id", viewer) + `)`
	}
	return `
	with recursive
	-- One step of comments_direct_roots for each agent that the person wrote to. A distinct read of
	-- the index passes over every conversation they have.
	step as (
		(select root.direct_session_id as session_id from comments root
		where $3::text[] is null and ` + agentRoot + `
		order by root.direct_session_id limit 1)
		union all
		select (select root.direct_session_id from comments root
			where ` + agentRoot + ` and root.direct_session_id > step.session_id
			order by root.direct_session_id limit 1)
		from step where step.session_id is not null
	),
	written_to as materialized (
		select session_id from step where session_id is not null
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
	listed as materialized (
		select held.session_id from (
			select session_id from marked
			union
			select session_id from user_agent_pin where login = $1 and ` + agentAsked + `
			union
			select written_to.session_id from written_to
			where written_to.session_id not in (select session_id from marked) and exists (
				select from ` + unreadFromTheFirstPostOn("written_to.session_id") + ` unread` + found + `
				offset 0)
		) held` + listed + `
	),
	page as materialized (
		select cut.session_id, cleared.cleared_before, through.read_through, pin.pinned_at,
		       greatest(cleared.cleared_before, through.read_through) as at,
		       cut.session_id in (select session_id from written_to) as written_to
		from (select session_id from listed order by session_id collate "C" limit $4 offset $5) cut
		left join lateral (select cleared_before from user_agent_state where login = $2 and session_id = cut.session_id offset 0) cleared on true
		left join lateral (select read_through from user_agent_read where login = $1 and session_id = cut.session_id offset 0) through on true
		left join lateral (select pinned_at from user_agent_pin where login = $1 and session_id = cut.session_id offset 0) pin on true
	),
	-- The replies of an agent with a mark are read from the mark on, and those of an agent without one
	-- from the person's own first posts: without a start, the first read is of every post that anybody
	-- exchanged with the agent. The first post is read by its id, or Postgres looks for it among all
	-- that the person wrote.
	unread_reply as (
		select page.session_id, page.cleared_before, page.read_through, page.pinned_at, reply.root_id, reply.id, reply.author
		from page left join lateral (
			select reply.id, reply.reply_to as root_id, reply.author from comments reply
			where page.written_to and reply.direct_session_id = page.session_id and reply.created_at > page.at
			  and (select ` + agentRoot + ` from comments root where root.id = reply.reply_to)
			  and ` + agentReplyUnread + `
			union all
			select unread.id, unread.root_id, unread.author from ` + unreadFromTheFirstPostOn("page.session_id") + ` unread
			where page.at is null
		) reply on true
	)` + seen + `
	select (select count(*)::int from listed), session_id, cleared_before, read_through, pinned_at, count(id)` + readable + `::int
	from (select) one left join unread_reply on true
	group by session_id, cleared_before, read_through, pinned_at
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
		return nil, 0, fmt.Errorf("read the person's agents: %w", err)
	}
	defer rows.Close()
	var states []agentState
	total := 0
	for rows.Next() {
		var session *string
		var clearedBefore, readThrough, pinnedAt *time.Time
		var unread int
		if err := rows.Scan(&total, &session, &clearedBefore, &readThrough, &pinnedAt, &unread); err != nil {
			return nil, 0, fmt.Errorf("read the person's agents: %w", err)
		}
		if session == nil {
			continue
		}
		states = append(states, agentState{session: *session, state: UserAgentState{
			ClearedBefore: apiform.TimestampPtr(clearedBefore), ReadThrough: apiform.TimestampPtr(readThrough),
			PinnedAt: apiform.TimestampPtr(pinnedAt), UnreadReplies: unread,
		}})
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("read the person's agents: %w", err)
	}
	return states, total, nil
}
