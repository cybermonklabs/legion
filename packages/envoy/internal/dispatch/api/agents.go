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

	"github.com/jackc/pgx/v5"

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

const agentOpenAskCountsSelect = `
		select a.author->>'id', count(*)::int
		from asks a
		left join issues i on i.key = a.issue_key
		where a.state = 'open'
			and a.author->>'kind' = 'session'
			and a.author->>'id' = any($1::text[])
			and (i.key is null or i.closed_at is null)
	`

const agentOpenAskCountsGroup = ` group by a.author->>'id'`

var agentVisibleOpenAskCountsQuery = agentOpenAskCountsSelect +
	` and ` + access.ItemOwnerClause("a.issue_key", "a.artifact_id", "$2") + agentOpenAskCountsGroup

func (s *server) agentOpenAskCounts(ctx context.Context, sessionIDs []string, visibility []byte) (map[string]int, error) {
	var rows pgx.Rows
	var err error
	if visibility == nil {
		rows, err = s.deps.Store.Pool.Query(ctx, agentOpenAskCountsSelect+agentOpenAskCountsGroup, sessionIDs)
	} else {
		rows, err = s.deps.Store.Pool.Query(ctx, agentVisibleOpenAskCountsQuery, sessionIDs, visibility)
	}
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

const agentLastActivitySelect = `
		select s.id, latest.created_at
		from unnest($1::text[]) s(id)
		cross join lateral (
			select e.created_at
			from events e
			where e.actor->>'kind' = 'session' and e.actor->>'id' = s.id
	`

const agentLastActivityOrder = ` order by e.created_at desc limit 1) latest`

const agentLastActivityQuery = agentLastActivitySelect + agentLastActivityOrder

var agentLastVisibleActivityQuery = agentLastActivitySelect + `
		and case when e.project_key is not null then ` + access.ProjectClause("e.project_key", "$2") +
	` else ` + access.ItemOwnerClause("e.issue_key", "e.artifact_id", "$2") + ` end ` + agentLastActivityOrder

func (s *server) agentLastActivity(ctx context.Context, sessionIDs []string, visibility []byte) (map[string]time.Time, error) {
	var rows pgx.Rows
	var err error
	if visibility == nil {
		rows, err = s.deps.Store.Pool.Query(ctx, agentLastActivityQuery, sessionIDs)
	} else {
		rows, err = s.deps.Store.Pool.Query(ctx, agentLastVisibleActivityQuery, sessionIDs, visibility)
	}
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

func (s *server) listAgents(w http.ResponseWriter, r *http.Request) {
	rows, ok := s.agentRows(w, r)
	if !ok {
		return
	}
	WriteJSON(w, http.StatusOK, rows)
}

func (s *server) agentRows(w http.ResponseWriter, r *http.Request) ([]agentResponse, bool) {
	if !s.requireAuthenticated(w, r) {
		return nil, false
	}
	listed, ok := s.rosterSessions(w, r)
	if !ok {
		return nil, false
	}
	if len(listed) == 0 {
		return []agentResponse{}, true
	}
	r, viewer, _, err := s.requestViewerOf(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return nil, false
	}
	visible, err := s.readRosterFieldVisibility(r.Context(), viewer, rosterCandidates(listed))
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
	// Keep the ordered index read and avoid owner lookups when the old list is already safe.
	var visibility []byte
	if !viewerSeesEveryRow(viewer) {
		visibility = access.VisibilityArgument(viewer)
	}
	openAsks, err := s.agentOpenAskCounts(r.Context(), sessionIDs, visibility)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return nil, false
	}
	activity, err := s.agentLastActivity(r.Context(), sessionIDs, visibility)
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
		roster = s.listRouteRoster(r.Context())
	}
	if !roster.answered {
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
	ID   []string `query:"id"`
	Role []string `query:"role"`
}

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
