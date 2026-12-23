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
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/listenerwire"
)

type agentResponse struct {
	SessionID      string                  `json:"session_id"`
	Title          string                  `json:"title"`
	Dir            string                  `json:"dir"`
	MachineID      string                  `json:"machine_id"`
	Host           string                  `json:"host"`
	MachineLabel   string                  `json:"machine_label,omitempty"`
	TmuxPlace      *listenerwire.TmuxPlace `json:"tmux_place,omitempty"`
	Roles          []string                `json:"roles"`
	Capabilities   []string                `json:"capabilities"`
	LastSeen       int64                   `json:"last_seen"`
	State          string                  `json:"state"`
	OpenAsks       int                     `json:"open_asks"`
	LastActivity   *string                 `json:"last_activity"`
	SuspendedSince string                  `json:"suspended_since,omitempty"`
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
	visible, err := s.visibleRosterFields(r, rosterCandidates(listed))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return nil, false
	}
	view := rosterView{server: s, request: r}
	defer view.close()
	sessions := make([]envoy.Session, 0, len(listed))
	for _, session := range listed {
		if visible[session.SessionID] && view.confirm(session.SessionID, session.State, session.MarkedAt) {
			sessions = append(sessions, session)
		}
	}
	if len(sessions) == 0 {
		// Nothing to look up: both aggregates would bind an empty id list and return no rows.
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
		var suspendedSince string
		if session.State == envoy.StateSuspended {
			suspendedSince = session.MarkedAt
		}
		if createdAt, ok := activity[session.SessionID]; ok {
			lastActivity = timestampPtr(&createdAt)
		}
		// A listener that predates the "host" field (packages/envoy/internal/session's
		// SessionEntry.Host) answers with none; fall back to the routing machine_id rather
		// than showing an empty machine on the Agents page during a partial rollout.
		rows = append(rows, agentResponse{
			SessionID: session.SessionID, Title: session.Title, Dir: session.Dir,
			MachineID: session.MachineID, Host: cmp.Or(session.Host, session.MachineID), MachineLabel: session.MachineLabel,
			TmuxPlace: session.TmuxPlace, Roles: session.Roles, Capabilities: session.Capabilities,
			LastSeen: session.LastSeen, State: session.State,
			OpenAsks:       openAsks[session.SessionID],
			LastActivity:   lastActivity,
			SuspendedSince: suspendedSince,
		})
	}
	return rows, true
}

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
		// The shared fetch uses the process lifetime, so its failure during shutdown says
		// nothing about the listener. Drain requests use their own context instead.
		roster = s.listRouteRoster(r.Context())
	}
	if !roster.answered {
		// The stored refusal is shared across processes. Preserve a listener refill and its
		// Retry-After instead of reporting the listener as unreachable.
		if roster.reason == model.RouteReasonRefilling {
			writeEnvoyRefilling(w, r, roster.retryAfter)
			return nil, false
		}
		s.writeEnvoyError(w, r, roster.err)
		return nil, false
	}
	return roster.sessions, true
}

type rosterCandidate struct {
	ID       string    `json:"id"`
	Projects *[]string `json:"projects,omitempty"`
}

func rosterCandidates(sessions []envoy.Session) []rosterCandidate {
	candidates := make([]rosterCandidate, len(sessions))
	for i, session := range sessions {
		candidates[i] = rosterCandidate{ID: session.SessionID, Projects: session.Projects}
	}
	return candidates
}

// A map entry admits the session's identity. Its value says whether the viewer can also see
// the fields of this particular roster row.
func (s *server) visibleRosterFields(r *http.Request, candidates []rosterCandidate) (map[string]bool, error) {
	if len(candidates) == 0 {
		return nil, nil
	}
	r, viewer, _, err := s.requestViewerOf(r)
	if err != nil {
		return nil, err
	}
	return s.readRosterFieldVisibility(r.Context(), viewer, candidates)
}

func (s *server) readRosterFieldVisibility(ctx context.Context, viewer model.Viewer, candidates []rosterCandidate) (map[string]bool, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select candidate.id, `+access.RosterFieldsClause("candidate.id", "candidate.projects", "$2")+`
		from jsonb_to_recordset($1::jsonb) as candidate(id text, projects jsonb)
		where `+access.SessionClause("candidate.id", "$2"), candidates, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	visible := make(map[string]bool, len(candidates))
	for rows.Next() {
		var id string
		var fields bool
		if err := rows.Scan(&id, &fields); err != nil {
			return nil, err
		}
		visible[id] = fields
	}
	return visible, rows.Err()
}

// rosterView confirms marks only for rows admitted by the viewer's session access clause.
// Display reads omit unavailable marks; a claim write makes its own authoritative read.
type rosterView struct {
	server  *server
	request *http.Request
	marks   context.Context
	cancel  context.CancelFunc
}

func (v *rosterView) close() {
	if v.cancel != nil {
		v.cancel()
	}
}

func (v *rosterView) confirm(id, state, markedAt string) bool {
	if state != envoy.StateSuspended {
		return true
	}
	read := v.server.deps.SessionSuspension
	if read == nil || markedAt == "" {
		return false
	}
	if v.marks == nil {
		v.marks, v.cancel = v.server.clock().WithTimeout(v.request.Context(), routeRosterTimeout)
	}
	if v.marks.Err() != nil {
		return false
	}
	standing, stamp, err := read(v.marks, id)
	return err == nil && standing && stamp == markedAt
}

// agentStateRow omits fields that change during otherwise unchanged work, so heartbeats do not
// invalidate a page's state read. LastSeen is null while live and preserves the listener's last
// registration time when unresponsive. open_asks and last_activity change with work; tmux_place
// rides every registration. Those fields belong only to the full agents list.
type agentStateRow struct {
	SessionID    string   `json:"session_id"`
	Title        string   `json:"title"`
	Dir          string   `json:"dir"`
	MachineID    string   `json:"machine_id"`
	Host         string   `json:"host"`
	MachineLabel string   `json:"machine_label,omitempty"`
	Roles        []string `json:"roles"`
	Capabilities []string `json:"capabilities"`
	State        string   `json:"state" enum:"live,unresponsive,suspended"`
	LastSeen     *int64   `json:"last_seen"`
}

type agentStatesQuery struct {
	pageQuery
	// ID is one session id a page draws, repeated.
	ID []string `query:"id"`
	// Role is one role token a page draws, repeated: the read lists the session that holds it.
	Role []string `query:"role"`
}

// A role has at most one holder, so the query's name bound also bounds the number of sessions.
// One page can therefore hold the entire answer. Missing ids have no row because they name
// sessions that are not running.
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
	selected := make([]envoy.Session, 0, len(query.ID)+len(query.Role))
	candidates := make([]rosterCandidate, 0, cap(selected))
	for _, session := range sessions {
		if _, named := ids[session.SessionID]; named || slices.ContainsFunc(session.Roles, holdsNamedRole) {
			selected = append(selected, session)
			candidates = append(candidates, rosterCandidate{ID: session.SessionID, Projects: session.Projects})
		}
	}
	visible, err := s.visibleRosterFields(r, candidates)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	view := rosterView{server: s, request: r}
	defer view.close()
	rows := []agentStateRow{}
	for _, session := range selected {
		if !visible[session.SessionID] || !view.confirm(session.SessionID, session.State, session.MarkedAt) {
			continue
		}
		row := agentStateRow{
			SessionID: session.SessionID, Title: session.Title, Dir: session.Dir, MachineID: session.MachineID,
			Host: cmp.Or(session.Host, session.MachineID), MachineLabel: session.MachineLabel, Roles: session.Roles,
			Capabilities: session.Capabilities, State: session.State,
		}
		if session.State == envoy.StateUnresponsive || (session.State == envoy.StateSuspended && session.LastSeen != 0) {
			row.LastSeen = &session.LastSeen
		}
		rows = append(rows, row)
	}
	slices.SortFunc(rows, func(left, right agentStateRow) int { return strings.Compare(left.SessionID, right.SessionID) })
	WriteJSON(w, http.StatusOK, pageOf(rows, query.pageQuery))
}

// Validate names before reading the roster. Duplicates count toward the bound because it limits
// the submitted query, not only the resulting session set.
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
