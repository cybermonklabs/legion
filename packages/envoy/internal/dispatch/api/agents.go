package api

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type agentResponse struct {
	envoy.Session
	OpenAsks     int     `json:"open_asks"`
	LastActivity *string `json:"last_activity"`
}

// agentOpenAskCounts counts each session's open asks on open issues and on project documents. The
// count reads the ask's row's state, not its node's: the one writer of an answer state writes the
// two in one transaction (asks.Settle), so they differ only inside a roll's window, between a
// process of the release before writing an answer state to the row alone and the decisions step's
// catch-up tick that states it on the node; R3 holds the reads that show an answer to the node,
// and a count shows none.
func (s *server) agentOpenAskCounts(ctx context.Context, sessionIDs []string) (map[string]int, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select a.author->>'id', count(*)::int
		from asks a
		left join issues i on i.key = a.issue_key
		where a.state = 'open'
			and a.author->>'kind' = 'session'
			and a.author->>'id' = any($1::text[])
			and (i.key is null or i.closed_at is null)
		group by a.author->>'id'
	`, sessionIDs)
	if err != nil {
		return nil, fmt.Errorf("query agent open asks: %w", err)
	}
	defer rows.Close()

	counts := make(map[string]int)
	for rows.Next() {
		var sessionID string
		var count int
		if err := rows.Scan(&sessionID, &count); err != nil {
			return nil, fmt.Errorf("scan agent open asks: %w", err)
		}
		counts[sessionID] = count
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate agent open asks: %w", err)
	}
	return counts, nil
}

// agentLastActivityQuery reads one session's newest event through
// events_session_actor_created_at_idx, ((actor->>'id'), created_at desc) where the actor is a
// session, and does that once for each session asked for: an ordered read that stops at its
// first row. Grouping max(created_at) instead reads every event each session ever wrote to keep
// one of them — 1,875 rows and 470 buffers to answer five sessions on the measurement database,
// against 20 buffers here — because Postgres has no index skip scan. The lateral repeats
// actor->>'kind' = 'session' because that index is partial on it, and it is joined with `cross
// join`, not a left join: a session with no event is a session the caller's map must not hold,
// which is what the grouped read answered by returning it no row.
const agentLastActivityQuery = `
		select s.id, e.created_at
		from unnest($1::text[]) s(id)
		cross join lateral (
			select created_at
			from events
			where actor->>'kind' = 'session' and actor->>'id' = s.id
			order by created_at desc
			limit 1
		) e
	`

func (s *server) agentLastActivity(ctx context.Context, sessionIDs []string) (map[string]time.Time, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, agentLastActivityQuery, sessionIDs)
	if err != nil {
		return nil, fmt.Errorf("query agent activity: %w", err)
	}
	defer rows.Close()

	activity := make(map[string]time.Time)
	for rows.Next() {
		var sessionID string
		var createdAt time.Time
		if err := rows.Scan(&sessionID, &createdAt); err != nil {
			return nil, fmt.Errorf("scan agent activity: %w", err)
		}
		activity[sessionID] = createdAt
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate agent activity: %w", err)
	}
	return activity, nil
}

// listAgents is readable by any authenticated caller: a session picks a target by the
// capabilities it advertises. Sending to a session without an issue needs the person scope
// (its route's OAuthScopes), since it writes to someone else's conversation. The list is
// the stored copy of the listener's sessions every process shares (readRouteRoster, the
// route_roster row), at most routeRosterTTL (5 s) old, so one listener call serves agents lists
// and issue reads alike; a listener that did not answer answers 503 for as long as that copy is a
// silence, a request that ends while it waits on the shared fetch answers 503 saying so, and a
// failed read of the stored copy answers as the database's error. Once the process is shutting
// down, a list the drain still serves asks the listener on its own request instead, since the
// shared fetch runs on the process's lifetime and can no longer answer.
//
// The copy carries the unresponsive sessions as well as the live ones, each row with its own
// `state`, so the Agents page shows a session that missed its heartbeats as stalled rather than
// dropping it: it is still working, still holds its claims, and is still a target a reader may
// pick (dispatch://INFRA-392).
func (s *server) listAgents(w http.ResponseWriter, r *http.Request) {
	rows, ok := s.agentRows(w, r)
	if !ok {
		return
	}
	WriteJSON(w, http.StatusOK, rows)
}

// agentRows is the list both versions of the agents route answer (listAgents says how it is
// read), newest heartbeat first, then by session id, or the refusal it writes and false.
func (s *server) agentRows(w http.ResponseWriter, r *http.Request) ([]agentResponse, bool) {
	if !s.requireAuthenticated(w, r) {
		return nil, false
	}
	listed, ok := s.rosterSessions(w, r)
	if !ok {
		return nil, false
	}
	if len(listed) == 0 {
		// Nothing to look up: both aggregates would bind an empty id list and return no rows.
		return []agentResponse{}, true
	}
	// The roster's list is every read's, so the sort orders a copy of it.
	sessions := slices.Clone(listed)
	sort.SliceStable(sessions, func(left, right int) bool {
		if sessions[left].LastSeen != sessions[right].LastSeen {
			return sessions[left].LastSeen > sessions[right].LastSeen
		}
		return sessions[left].SessionID < sessions[right].SessionID
	})
	sessionIDs := make([]string, len(sessions))
	for index, session := range sessions {
		sessionIDs[index] = session.SessionID
	}
	openAsks, err := s.agentOpenAskCounts(r.Context(), sessionIDs)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return nil, false
	}
	activity, err := s.agentLastActivity(r.Context(), sessionIDs)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return nil, false
	}

	rows := make([]agentResponse, 0, len(sessions))
	for _, session := range sessions {
		var lastActivity *string
		if createdAt, ok := activity[session.SessionID]; ok {
			lastActivity = timestampPtr(&createdAt)
		}
		// A listener that predates the "host" field (packages/envoy/internal/session's
		// SessionEntry.Host) answers with none; fall back to the routing machine_id rather
		// than showing an empty machine on the Agents page during a partial rollout.
		session.Host = cmp.Or(session.Host, session.MachineID)
		rows = append(rows, agentResponse{
			Session:      session,
			OpenAsks:     openAsks[session.SessionID],
			LastActivity: lastActivity,
		})
	}
	return rows, true
}

// rosterSessions is the session list of Dispatch's copy of the listener's answer, which the agents
// list and the states read of both versions answer from (listAgents says how it is read), or the
// refusal it writes and false. The list is in the listener's order and is every read's, so a
// caller sorts or changes a copy of it.
func (s *server) rosterSessions(w http.ResponseWriter, r *http.Request) ([]envoy.Session, bool) {
	if s.deps.Envoy == nil {
		writeError(w, r, apicode.EnvoyUnavailable, "ENVOY_URL is not configured")
		return nil, false
	}

	roster, err := s.readRouteRoster(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return nil, false
	}
	if !roster.answered && s.lifetime.Err() != nil {
		// The process is shutting down: the shared fetch runs on its lifetime, so it has ended or
		// failed at once, and its silence says nothing about the listener. A request the drain
		// still serves asks the listener on its own context instead, as every agents list did
		// before the copy existed.
		roster = s.listRouteRoster(r.Context())
	}
	if !roster.answered {
		// The roster's reason is the one every process reads, stored on the row beside the
		// answer, so a refill one process met answers ENVOY_REFILLING here too, with the
		// Retry-After the listener sent, and never ENVOY_UNAVAILABLE: the listener answered, so it
		// is not unreachable (readIssueListing, the issue list of both versions, refuses a judged
		// filter the same way).
		if roster.reason == model.RouteReasonRefilling {
			writeEnvoyRefilling(w, r, roster.retryAfter)
			return nil, false
		}
		s.writeEnvoyError(w, r, roster.err)
		return nil, false
	}
	return roster.sessions, true
}

// agentStateRow is one item of GET /api/v1/agents/states and GET /api/v2/agents/states: what a
// page draws of a session it names, as Dispatch's copy of the listener's session list holds it,
// and no field that moves while the session works on unchanged. State is the listener's own
// judgement of the session's last registration (envoy.Session.State); LastSeen is that
// registration's epoch milliseconds for an unresponsive session and null for a live one, whose
// every heartbeat moves it. Host is MachineID where the listener names none, as agentRows answers
// it. open_asks, last_activity and tmux_place, which the agents list answers, are left out: the
// first two move with the session's own work and the third rides every registration, and only a
// page that reads every session draws them.
type agentStateRow struct {
	SessionID    string   `json:"session_id"`
	Title        string   `json:"title"`
	Dir          string   `json:"dir"`
	MachineID    string   `json:"machine_id"`
	Host         string   `json:"host"`
	Roles        []string `json:"roles"`
	Capabilities []string `json:"capabilities"`
	State        string   `json:"state" enum:"live,unresponsive"`
	LastSeen     *int64   `json:"last_seen"`
}

// agentStatesQuery is GET /api/v1/agents/states's query: the sessions a page draws, by id, and the
// roles it draws, by token, 1 to contracts.KnownSessionsMax values in all (checkAgentStatesQuery),
// and the page of the answer.
type agentStatesQuery struct {
	pageQuery
	// ID is one session id a page draws, repeated.
	ID []string `query:"id"`
	// Role is one role token a page draws, repeated: the read lists the session that holds it.
	Role []string `query:"role"`
}

// listAgentStates answers GET /api/v1/agents/states and GET /api/v2/agents/states: the state row
// (agentStateRow) of each session of the copy the agents list reads (rosterSessions: at most
// routeRosterTTL old, with the same drain fallback and refusals) whose id the query names or that
// holds a role it names, each once, ordered by session id. A named id the copy does not list has
// no row: that session is not running. A role's claim names one session (the listener's
// RolesBySession), so the at most contracts.KnownSessionsMax values a query names list at most that
// many sessions, which one page of the route's bounds holds. A page polls this read for the
// sessions and roles it draws, so its answer changes only when one of them does.
func (s *server) listAgentStates(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	query := v2Query[agentStatesQuery](r)
	if err := checkAgentStatesQuery(query); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	sessions, ok := s.rosterSessions(w, r)
	if !ok {
		return
	}
	ids := make(map[string]struct{}, len(query.ID))
	for _, id := range query.ID {
		ids[id] = struct{}{}
	}
	roles := make(map[string]struct{}, len(query.Role))
	for _, role := range query.Role {
		roles[role] = struct{}{}
	}
	holdsNamedRole := func(role string) bool {
		_, named := roles[role]
		return named
	}
	rows := []agentStateRow{}
	for _, session := range sessions {
		if _, named := ids[session.SessionID]; !named && !slices.ContainsFunc(session.Roles, holdsNamedRole) {
			continue
		}
		rows = append(rows, agentStateRowOf(session))
	}
	slices.SortFunc(rows, func(left, right agentStateRow) int { return strings.Compare(left.SessionID, right.SessionID) })
	WriteJSON(w, http.StatusOK, pageOf(rows, query.pageQuery))
}

// agentStateRowOf is session's state row (agentStateRow), which the states read answers and the
// agents list view holds (live_list_agents.go): MachineID for a host the listener names none of, as
// agentRows answers it, and last_seen for a session that is not live alone.
func agentStateRowOf(session envoy.Session) agentStateRow {
	row := agentStateRow{
		SessionID: session.SessionID, Title: session.Title, Dir: session.Dir, MachineID: session.MachineID,
		Host: cmp.Or(session.Host, session.MachineID), Roles: session.Roles, Capabilities: session.Capabilities,
		State: session.State,
	}
	if session.State != envoy.StateLive {
		row.LastSeen = &session.LastSeen
	}
	return row
}

// checkAgentStatesQuery holds a states read's query to its rule before anything is read, each
// refusal 400 INVALID_QUERY naming the parameter: neither id nor role, more than
// contracts.KnownSessionsMax values in all (counted as sent, duplicates included), an empty value,
// and a value longer than knownSessionIDMax, the longest target id a reference in text names.
func checkAgentStatesQuery(query agentStatesQuery) error {
	switch named := len(query.ID) + len(query.Role); {
	case named == 0:
		return errorf(apicode.InvalidQuery,
			"id or role is required: name each session a page draws in an id parameter of its own and each role in a "+
				"role parameter of its own, 1 to %d values in all", contracts.KnownSessionsMax)
	case named > contracts.KnownSessionsMax:
		return errorf(apicode.InvalidQuery,
			"id and role name at most %d values in all (%d named)", contracts.KnownSessionsMax, named)
	}
	for _, parameter := range []struct {
		key    string
		values []string
	}{{"id", query.ID}, {"role", query.Role}} {
		for _, value := range parameter.values {
			switch {
			case value == "":
				return errorf(apicode.InvalidQuery, "%s holds an empty value", parameter.key)
			case len(value) > knownSessionIDMax:
				return errorf(apicode.InvalidQuery,
					"%s names a value of %d bytes, and no reference in text names one longer than %d",
					parameter.key, len(value), knownSessionIDMax)
			}
		}
	}
	return nil
}
