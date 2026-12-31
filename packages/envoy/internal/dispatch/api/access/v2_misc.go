package access

import (
	"encoding/json"
	"fmt"
	"net/http"

	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/envoy"
)

type agentsV2Query struct {
	core.PageQuery `dispatch:"private"`
	After          *string `query:"after"`
	Before         *string `query:"before"`
}

var lastSeenPosition = core.PositionField{Field: "last_seen,session_id", Type: core.PositionTimeAndID, Moves: true}

type agentPosition struct {
	LastSeen  int64
	sessionID string
}

func readAgentPosition(name string, raw *string) (*agentPosition, error) {
	if raw == nil {
		return nil, nil
	}
	at, id, found := strings.Cut(*raw, ",")
	when, err := time.Parse(time.RFC3339Nano, at)
	if !found || err != nil {
		return nil, core.Errorf(apicode.PositionInvalid,
			"%s reads the agents' %s, an RFC3339 time and a session id joined by a comma; %q is none", name, lastSeenPosition.Field, *raw)
	}
	return &agentPosition{LastSeen: when.UnixMilli(), sessionID: id}, nil
}

var agentRosterNotStoredRefusal = apicode.Refusal{Condition: apicode.AgentRosterNotStored, Code: apicode.DatabaseUnavailable}

const agentRosterNotStoredRetryAfter = int(core.RouteRosterTTL / time.Second)

func agentsPageStatement(order, Seen string, ranges ...string) string {
	reads := make([]string, 0, len(ranges)+1)
	page := make([]string, len(ranges))
	source, total := "agent_roster", "coalesce(kept.sessions, 0)"
	if Seen != "" {
		reads = append(reads, `seen as materialized (
		select r.session_id, r.last_seen from agent_roster r
		where r.session_id = any(array(select asked.id from (`+Seen+`) asked))
	)`)
		source, total = "seen", "(select count(*) from seen)"
	}
	left := "$1::bigint"
	for index, condition := range ranges {
		name := fmt.Sprintf("range%d", index+1)
		where := ""
		if condition != "" {
			where = "where " + condition
		}
		reads = append(reads, name+` as materialized (
		select r.session_id, r.last_seen from `+source+` r `+where+`
		order by `+order+`
		limit `+left+`
	)`)
		page[index] = `select session_id, last_seen from ` + name
		left += ` - (select count(*) from ` + name + `)`
	}
	return `
	with ` + strings.Join(reads, `,
	`) + `
	select kept.sent_at, ` + total + `, listed.session, coalesce(listed.state, ''),
	       coalesce(listed.open_asks, 0), listed.last_activity
	from (values (true)) as one (present)
	left join agent_roster_state kept on true
	left join lateral (
		select page.last_seen, page.session_id, roster.session, roster.state,
		       activity.open_asks, activity.last_activity
		from (` + strings.Join(page, ` union all `) + `) page
		cross join lateral (
			select k.session, k.state from agent_roster k where k.session_id = page.session_id offset 0
		) roster
		left join lateral (
			select a.open_asks, a.last_activity from agent_activity a where a.session_id = page.session_id offset 0
		) activity on true
	) listed on true
	order by listed.last_seen desc, listed.session_id collate "C"`
}

const (
	agentsListOrder    = `r.last_seen desc, r.session_id collate "C"`
	agentsReverseOrder = `r.last_seen, r.session_id collate "C" desc`
)

type agentsPageStatements struct {
	every, Seen string
}

func agentsPages(order string, params int, ranges ...string) agentsPageStatements {
	return agentsPageStatements{
		every: agentsPageStatement(order, "", ranges...),
		Seen:  agentsPageStatement(order, agentsSeenIDs(params+1), ranges...),
	}
}

var (
	agentsFirstPage = agentsPages(agentsListOrder, 1, "")
	agentsPageAfter = agentsPages(agentsListOrder, 3,
		`r.last_seen = $2::bigint and r.session_id collate "C" > $3::text`,
		`r.last_seen < $2::bigint`)
	agentsPageBefore = agentsPages(agentsReverseOrder, 3,
		`r.last_seen = $2::bigint and r.session_id collate "C" < $3::text`,
		`r.last_seen > $2::bigint`)
	agentsPageBetween = agentsPages(agentsListOrder, 5,
		`r.last_seen = $2::bigint and r.session_id collate "C" > $3::text and r.session_id collate "C" < $5::text and $2::bigint = $4::bigint`,
		`r.last_seen = $2::bigint and r.session_id collate "C" > $3::text and $2::bigint > $4::bigint`,
		`r.last_seen < $2::bigint and r.last_seen > $4::bigint`,
		`r.last_seen = $4::bigint and r.session_id collate "C" < $5::text and $2::bigint > $4::bigint`)
)

func pageOfAgents(limit int, after, before *agentPosition, Seen *agentsSeen) (string, []any) {
	var statements agentsPageStatements
	var binds []any
	switch {
	case after != nil && before != nil:
		statements, binds = agentsPageBetween, []any{limit, after.LastSeen, after.sessionID, before.LastSeen, before.sessionID}
	case after != nil:
		statements, binds = agentsPageAfter, []any{limit, after.LastSeen, after.sessionID}
	case before != nil:
		statements, binds = agentsPageBefore, []any{limit, before.LastSeen, before.sessionID}
	default:
		statements, binds = agentsFirstPage, []any{limit}
	}
	if Seen == nil {
		return statements.every, binds
	}
	return statements.Seen, append(binds, Seen.viewer, Seen.podIDs, Seen.podOwners, Seen.person)
}

func (s *Server) listAgentsV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[agentsV2Query](r)
	after, err := readAgentPosition("after", query.After)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	before, err := readAgentPosition("before", query.Before)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	roster, ok := s.AgentsRoster(w, r, true)
	if !ok {
		return
	}
	Seen, err := s.agentsPageSeen(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	statement, binds := pageOfAgents(query.Limit, after, before, Seen)
	rows, err := s.Deps.Store.Pool.Query(r.Context(), statement, binds...)
	if err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read a page of agent_roster: %w", err))
		return
	}
	defer rows.Close()
	var kept *time.Time
	var total int
	sessions := make([]envoy.Session, 0, query.Limit)
	activities := make([]agentActivity, 0, query.Limit)
	for rows.Next() {
		var session []byte
		var state string
		var activity agentActivity
		if err := rows.Scan(&kept, &total, &session, &state, &activity.openAsks, &activity.lastActivity); err != nil {
			s.WriteHandlerError(w, r, fmt.Errorf("scan a page of agent_roster: %w", err))
			return
		}
		if session == nil {
			continue
		}
		var listed envoy.Session
		if err := json.Unmarshal(session, &listed); err != nil {
			s.WriteHandlerError(w, r, fmt.Errorf("decode a session of agent_roster: %w", err))
			return
		}
		listed.State = state
		sessions = append(sessions, listed)
		activities = append(activities, activity)
	}
	if err := rows.Err(); err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read a page of agent_roster: %w", err))
		return
	}
	if kept == nil || kept.Before(roster.SentAt()) {
		refusal := core.Errorf(apicode.DatabaseUnavailable,
			"the agent list the listener answered could not be stored; try again in a moment")
		refusal.RetryAfter = agentRosterNotStoredRetryAfter
		s.WriteHandlerError(w, r, refusal)
		return
	}
	if sessions, err = s.withoutHiddenRoles(r.Context(), sessions); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if Seen != nil {
		ids := make([]string, len(sessions))
		for index, session := range sessions {
			ids[index] = session.SessionID
		}
		live, err := s.liveAgentActivity(r.Context(), ids)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		for index, id := range ids {
			activities[index] = live[id]
		}
	}
	items := make([]core.AgentResponse, len(sessions))
	for index, session := range sessions {
		items[index] = agentAnswerRow(session, activities[index])
	}
	core.WriteJSON(w, http.StatusOK, core.NewPage(items, total, query.PageQuery))
}

type usersV2Query struct {
	core.PageQuery `dispatch:"private"`
}

func (s *Server) listUsersV2(w http.ResponseWriter, r *http.Request) {
	users, err := s.signedInUsers(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, core.PageOf(users, core.V2Query[usersV2Query](r).PageQuery))
}
