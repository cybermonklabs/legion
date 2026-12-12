package api

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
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
//
// ?id=<session id> and ?role=<role name>, each repeatable, answer the
// list's rows of those sessions and of the sessions holding those roles alone, in the list's order
// (namedSessions); with neither the answer is the whole list.
func (s *server) listAgents(w http.ResponseWriter, r *http.Request) {
	named, err := parseNamedSessions(r.URL.Query())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	rows, ok := s.agentRows(w, r, named)
	if !ok {
		return
	}
	WriteJSON(w, http.StatusOK, rows)
}

// namedSessions names the sessions id selects and the roles role selects, whose holders the
// list keeps. The zero value names none, which keeps every
// session: the whole list, which GET /api/v2/agents answers too.
type namedSessions struct {
	ids, roles []string
}

// parseNamedSessions reads namedSessions from query: 1 to contracts.KnownSessionsMax values of id
// and role in all, counted as sent, each id a session id as GET /api/v1/agents/known takes one
// (text.IsSessionID, at most knownSessionIDMax bytes) and each role not empty. Anything else is
// 400 INVALID_QUERY naming the parameter.
func parseNamedSessions(query url.Values) (namedSessions, error) {
	named := namedSessions{ids: query["id"], roles: query["role"]}
	if total := len(named.ids) + len(named.roles); total > contracts.KnownSessionsMax {
		return namedSessions{}, errorf(apicode.InvalidQuery,
			"id and role name at most %d sessions and roles in all (%d named)", contracts.KnownSessionsMax, total)
	}
	for _, id := range named.ids {
		if len(id) > knownSessionIDMax || !text.IsSessionID(id) {
			return namedSessions{}, errorf(apicode.InvalidQuery,
				"id %q is not a session id: one is not empty, is at most %d bytes, and holds no whitespace, no control "+
					"character and none of the characters that end a reference in text", id, knownSessionIDMax)
		}
	}
	for _, role := range named.roles {
		if strings.TrimSpace(role) == "" {
			return namedSessions{}, errorf(apicode.InvalidQuery, "role must name a role: an empty role names no session")
		}
	}
	return named, nil
}

// none reports whether no session id or role is named.
func (named namedSessions) none() bool {
	return len(named.ids) == 0 && len(named.roles) == 0
}

// keeps is whether the list keeps session: every session where named names none, else a session
// id names or one holding a role role names.
func (named namedSessions) keeps(session envoy.Session) bool {
	if named.none() {
		return true
	}
	return slices.Contains(named.ids, session.SessionID) ||
		slices.ContainsFunc(session.Roles, func(role string) bool { return slices.Contains(named.roles, role) })
}

// agentRows is the list both versions of the agents route answer (listAgents says how it is
// read), newest heartbeat first, then by session id, of the sessions named keeps, or the refusal it
// writes and false. The counts and the activity are read for the kept sessions alone.
func (s *server) agentRows(w http.ResponseWriter, r *http.Request, named namedSessions) ([]agentResponse, bool) {
	if !s.requireAuthenticated(w, r) {
		return nil, false
	}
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
		// Retry-After the listener sent, never the unreachable listener dispatch://INFRA-261
		// forbids (readIssueListing, the issue list of both versions, refuses a judged filter the
		// same way).
		if roster.reason == model.RouteReasonRefilling {
			writeEnvoyRefilling(w, r, roster.retryAfter)
			return nil, false
		}
		s.writeEnvoyError(w, r, roster.err)
		return nil, false
	}
	if len(roster.sessions) == 0 {
		// Nothing to look up: both aggregates would bind an empty id list and return no rows.
		return []agentResponse{}, true
	}
	// The roster's list is every read's, so the sort orders a copy of it, which the option narrows.
	sessions := slices.Clone(roster.sessions)
	if !named.none() {
		sessions = slices.DeleteFunc(sessions, func(session envoy.Session) bool { return !named.keeps(session) })
	}
	if len(sessions) == 0 {
		return []agentResponse{}, true
	}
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
