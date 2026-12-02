package api

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type agentResponse struct {
	envoy.Session
	// Projects shadows the embedded session's list, which encoding/json serves in its place, and
	// nothing sets it, so no row names a session's projects: a viewer of PUB would read PRIV's key,
	// and a listed session's row would change in a deployment with no private project.
	// The OpenAPI document declares neither field (unservedFields).
	Projects     []string `json:"projects,omitempty"`
	OpenAsks     int      `json:"open_asks"`
	LastActivity *string  `json:"last_activity"`
}

// agentOpenAskCounts counts each session's open asks on open issues and on project documents. The
// asks are found by their author, a session the list answers the viewer, through
// dispatch_session_asks (plan D6, form F2, migration 20261129182417), which reads
// asks_session_author_created_at_id_idx as the owner: under row security no index serves the
// author's expression. Each ask it answers is read by its id under row security, so a count holds
// only the asks the viewer reads. The count reads the ask's row's state, not its node's: the one
// writer of an answer state writes the two in one transaction (asks.Settle), so they differ only
// inside a roll's window, between a process of the release before writing an answer state to the
// row alone and the decisions step's catch-up tick that states it on the node; R3 holds the reads
// that show an answer to the node, and a count shows none.
func (s *server) agentOpenAskCounts(ctx context.Context, sessionIDs []string) (map[string]int, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, agentOpenAskCountsQuery, sessionIDs)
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

// agentOpenAskCountsQuery is agentOpenAskCounts' read, $1 the sessions: the asks
// dispatch_session_asks answers for them, each read by its id under row security.
const agentOpenAskCountsQuery = `
		select a.author->>'id', count(*)::int
		from asks a
		left join issues i on i.key = a.issue_key
		where a.id in (select found.id from public.dispatch_session_asks($1::text[]) found)
			and a.state = 'open'
			and (i.key is null or i.closed_at is null)
		group by a.author->>'id'
	`

// agentLastActivityQuery reads one session's newest event, and does that once for each session
// asked for. dispatch_session_last_event (plan D6, form F3, migration 20261129182417) reads it
// through events_session_actor_created_at_idx, ((actor->>'id'), created_at desc) where the actor
// is a session, as the owner, the newest event events' own rule passes: an ordered read that
// stops at its first row, which under row security no index would serve, since the index keys an
// expression of the actor. Grouping max(created_at) instead reads every event each session ever
// wrote to keep one of them — 1,875 rows and 470 buffers to answer five sessions on the
// measurement database, against 20 buffers here — because Postgres has no index skip scan. The
// event it answers is read by its id under row security. Both laterals are joined with `cross
// join`, not a left join: a session with no event is a session the caller's map must not hold,
// which is what the grouped read answered by returning it no row.
const agentLastActivityQuery = `
		select s.id, e.created_at
		from unnest($1::text[]) s(id)
		cross join lateral public.dispatch_session_last_event(s.id) newest
		cross join lateral (select created_at from events where id = newest.id offset 0) e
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

// agentSessionSeen is the session rule every read of the agents a caller sees keeps
// (access.SessionClause) for the session idExpr names and the request's viewer, whose settings
// the request store sent (dispatch_viewer()): the agents list (agentSessionsSeenQuery) and the
// known-sessions read (knownSessionsStatement). With no private project an open viewer passes
// every session in the clause's own SQL and reads no row, so each read is as before a project
// could be private.
func agentSessionSeen(idExpr string) string {
	return access.SessionClause(idExpr, "(select dispatch_viewer())")
}

// agentSessionsSeenQuery keeps, of $1 the listed sessions' ids, each one the session rule passes
// for the request's viewer (agentSessionSeen).
var agentSessionsSeenQuery = `
		select listed.id
		from unnest($1::text[]) as listed (id)
		where ` + agentSessionSeen("listed.id")

// sessionsSeenThrough is the set of sessionIDs the request's viewer may see
// (agentSessionsSeenQuery), read through q, which sends the request's viewer (dispatch_viewer()):
// the request store's pool, for the agents list of both versions (agentRows), or a write's own
// transaction, which a write that judges a session's sight asks whether its writer sees that
// session (refusalOfSeenSession).
func sessionsSeenThrough(ctx context.Context, q queryer, sessionIDs []string) (map[string]bool, error) {
	rows, err := q.Query(ctx, agentSessionsSeenQuery, sessionIDs)
	if err != nil {
		return nil, fmt.Errorf("query the agents the viewer sees: %w", err)
	}
	defer rows.Close()
	seen := make(map[string]bool, len(sessionIDs))
	for rows.Next() {
		var sessionID string
		if err := rows.Scan(&sessionID); err != nil {
			return nil, fmt.Errorf("scan the agents the viewer sees: %w", err)
		}
		seen[sessionID] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate the agents the viewer sees: %w", err)
	}
	return seen, nil
}

// listAgents is readable by any authenticated caller: a session picks a target by the
// capabilities it advertises. Sending to a session without an issue needs the person scope
// (its route's caller rule, callerPerson), since it writes to someone else's conversation. The list is
// the stored copy of the listener's sessions every process shares (readRouteRoster, the
// route_roster row), at most routeRosterTTL (5 s) old, so one listener call serves agents lists
// and issue reads alike; a listener that did not answer answers 503 for as long as that copy is a
// silence, a request that ends while it waits on the shared fetch answers 503 saying so, and a
// failed read of the stored copy answers as the database's error. Once the process is shutting
// down, a list the drain still serves asks the listener on its own request instead, since the
// shared fetch runs on the process's lifetime and can no longer answer. The list holds only the
// sessions the session rule passes for the caller's viewer (access.SessionClause): its own, and,
// while a project is private, another only once session_projects is filled and as the rule says,
// and every session as before while no project is private.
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
		// Nothing to look up: the session rule's read and both aggregates would bind an empty id
		// list and return no rows.
		return []agentResponse{}, true
	}
	// The roster's list is every read's, so the sessions the viewer sees are copied out of it, and
	// the sort orders the copy. A viewer that sees every project (model.Viewer.SeesEveryProject),
	// whom the session rule passes every session, keeps the whole list, so nothing is asked.
	var sessions []envoy.Session
	if viewer, _ := store.ViewerFrom(r.Context()); viewer.SeesEveryProject() {
		sessions = slices.Clone(roster.sessions)
	} else {
		listed := make([]string, len(roster.sessions))
		for index, session := range roster.sessions {
			listed[index] = session.SessionID
		}
		seen, err := sessionsSeenThrough(r.Context(), s.deps.Store.Pool, listed)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return nil, false
		}
		sessions = make([]envoy.Session, 0, len(seen))
		for _, session := range roster.sessions {
			if seen[session.SessionID] {
				sessions = append(sessions, session)
			}
		}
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
