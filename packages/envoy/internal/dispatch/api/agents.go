package api

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type agentResponse struct {
	envoy.Session
	OpenAsks     int     `json:"open_asks"`
	LastActivity *string `json:"last_activity"`
}

// agentActivityQuery reads the kept counts of the sessions $1 names from agent_activity
// (migration 20261203100856), one probe of its primary key each: a session's open asks on open
// issues and on project documents, and the created_at of its newest event. A session that holds
// no row has neither, which the caller reads as zero asks and no activity. The triggers on events,
// asks and issues.closed_at keep each row equal to the two reads the agents list made before it
// (frozenAgentOpenAskCounts and frozenAgentLastActivity, list_pages_test.go, hold them as
// 5273c550 sent them), for every writer of either build, and the boot's fill counts what was
// stored before them, so the list answers the same counts without reading a session's asks or
// events. The count reads the ask row's state, not its node's: the one writer of an answer state
// writes the two in one transaction (asks.Settle), so they differ only inside a roll's window,
// between a process of the release before writing an answer state to the row alone and the
// decisions step's catch-up tick that states it on the node; R3 holds the reads that show an
// answer to the node, and a count shows none.
const agentActivityQuery = `
		select k.session_id, k.open_asks, k.last_activity
		from agent_activity k
		where k.session_id = any($1::text[])
	`

// agentActivity is a session's kept counts: its open asks, and the time of its newest event, nil
// for none.
type agentActivity struct {
	openAsks     int
	lastActivity *time.Time
}

// agentActivities reads agent_activity for every session sessionIDs names, in one statement
// (agentActivityQuery), answering a map that holds only the sessions with a row.
func (s *server) agentActivities(ctx context.Context, sessionIDs []string) (map[string]agentActivity, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, agentActivityQuery, sessionIDs)
	if err != nil {
		return nil, fmt.Errorf("query agent activity: %w", err)
	}
	defer rows.Close()

	activity := make(map[string]agentActivity, len(sessionIDs))
	for rows.Next() {
		var sessionID string
		var kept agentActivity
		if err := rows.Scan(&sessionID, &kept.openAsks, &kept.lastActivity); err != nil {
			return nil, fmt.Errorf("scan agent activity: %w", err)
		}
		activity[sessionID] = kept
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate agent activity: %w", err)
	}
	return activity, nil
}

// agentAnswerRow is one row of either agents list: session as the listener answered it, with the
// machine_id standing in for a host the listener did not name, and its kept counts.
func agentAnswerRow(session envoy.Session, kept agentActivity) agentResponse {
	// A listener that predates the "host" field (packages/envoy/internal/session's
	// SessionEntry.Host) answers with none; fall back to the routing machine_id rather than
	// showing an empty machine on the Agents page during a partial rollout.
	session.Host = cmp.Or(session.Host, session.MachineID)
	return agentResponse{Session: session, OpenAsks: kept.openAsks, LastActivity: timestampPtr(kept.lastActivity)}
}

// listAgents is readable by any authenticated caller: a session picks a target by the
// capabilities it advertises. Sending to a session without an issue needs the person scope
// (its route's OAuthScopes), since it writes to someone else's conversation. The list is
// the stored copy of the listener's sessions every process shares (agentsRoster), each with its
// kept counts (agentActivityQuery).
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

// agentsRoster is the roster both versions of the agents route list, or the refusal it writes
// and false: the stored copy of the listener's sessions every process shares (readRouteRoster,
// the route_roster row), at most routeRosterTTL (5 s) old, so one listener call serves agents
// lists and issue reads alike. A listener that did not answer answers 503 for as long as that copy
// is a silence, a request that ends while it waits on the shared fetch answers 503 saying so,
// logged 499 where its own client closed it (writeEnvoyError), and a failed read of the stored
// copy answers as the database's error. Once the process is shutting down, a list the drain still
// serves asks the listener on its own request instead, since the shared fetch runs on the
// process's lifetime and can no longer answer, and an end-to-end process in the uncached mode
// (Deps.ListenerRosterUncached) asks the listener on every list's own request. Such an answer is
// stored first (fetchAndStoreRouteRoster) where keep is true, which GET /api/v2/agents asks,
// since its page reads agent_roster, the stored roster's rows, and must page the roster the
// request accepted; GET /api/v1/agents lists the roster it holds in Go and stores nothing, as
// before the kept rows, so its read writes no row (visual_shot_reads_test.go).
func (s *server) agentsRoster(w http.ResponseWriter, r *http.Request, keep bool) (routeRoster, bool) {
	if !s.requireAuthenticated(w, r) {
		return routeRoster{}, false
	}
	if s.deps.Envoy == nil {
		writeError(w, r, apicode.EnvoyUnavailable, "ENVOY_URL is not configured")
		return routeRoster{}, false
	}

	ownFetch := func() (routeRoster, error) {
		if keep {
			return s.fetchAndStoreRouteRoster(r.Context())
		}
		return s.listRouteRoster(r.Context()), nil
	}
	var roster routeRoster
	var err error
	if s.deps.ListenerRosterUncached {
		started := time.Now()
		roster, err = ownFetch()
		accesslog.TimingOf(r.Context()).AddRosterWait(time.Since(started))
	} else {
		roster, err = s.readRouteRoster(r.Context())
	}
	if err == nil && !roster.answered && s.lifetime.Err() != nil {
		// The process is shutting down: the shared fetch runs on its lifetime, so it has ended or
		// failed at once, and its silence says nothing about the listener. A request the drain
		// still serves asks the listener on its own context instead, as every agents list did
		// before the copy existed.
		roster, err = ownFetch()
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return routeRoster{}, false
	}
	if !roster.answered {
		// The roster's reason is the one every process reads, stored on the row beside the
		// answer, so a refill one process met answers ENVOY_REFILLING here too, with the
		// Retry-After the listener sent, never the unreachable listener dispatch://INFRA-261
		// forbids (readIssueListing, the issue list of both versions, refuses a judged filter the
		// same way).
		if roster.reason == model.RouteReasonRefilling {
			writeEnvoyRefilling(w, r, roster.retryAfter)
			return routeRoster{}, false
		}
		s.writeEnvoyError(w, r, roster.err)
		return routeRoster{}, false
	}
	return roster, true
}

// agentRows is GET /api/v1/agents' list (listAgents says how it is read): every session of the
// roster the request accepted (agentsRoster), newest heartbeat first, then by session id, each
// with the counts agent_activity keeps for it, read for every listed session in one primary-key
// statement; or the refusal it writes and false. It answers the roster this process holds, stored
// or not, so a roster whose store the database refused is still listed, as before the kept rows.
func (s *server) agentRows(w http.ResponseWriter, r *http.Request) ([]agentResponse, bool) {
	roster, ok := s.agentsRoster(w, r, false)
	if !ok {
		return nil, false
	}
	if len(roster.sessions) == 0 {
		// Nothing to look up: the read would bind an empty id list and return no rows.
		return []agentResponse{}, true
	}
	// The roster's list is every read's, so the sort orders a copy of it.
	sessions := slices.Clone(roster.sessions)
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
	activity, err := s.agentActivities(r.Context(), sessionIDs)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return nil, false
	}

	rows := make([]agentResponse, 0, len(sessions))
	for _, session := range sessions {
		rows = append(rows, agentAnswerRow(session, activity[session.SessionID]))
	}
	return rows, true
}
