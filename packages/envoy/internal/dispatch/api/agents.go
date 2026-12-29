package api

import (
	"cmp"
	"context"
	"errors"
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
	"github.com/sjawhar/envoy/internal/dispatch/podview"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/marks"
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

func (s *server) listAgents(w http.ResponseWriter, r *http.Request) {
	rows, ok := s.agentRows(w, r)
	if !ok {
		return
	}
	WriteJSON(w, http.StatusOK, rows)
}

func (s *server) agentRows(w http.ResponseWriter, r *http.Request) ([]agentResponse, bool) {
	listed, ok := s.rosterSessions(w, r)
	if !ok {
		return nil, false
	}
	if len(listed) == 0 {
		return []agentResponse{}, true
	}
	sessions, err := s.shownRosterRows(r, listed)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return nil, false
	}
	if len(sessions) == 0 {
		return []agentResponse{}, true
	}
	if sessions, err = s.withoutHiddenRoles(r.Context(), sessions); err != nil {
		s.writeHandlerError(w, r, err)
		return nil, false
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

// rosterFieldVisibilityStatement admits each candidate SessionClause shows the viewer, with
// whether RosterFieldsClause also shows it that row's current fields.
var rosterFieldVisibilityStatement = `
		select candidate.id, ` + access.RosterFieldsClause("candidate.id", "candidate.projects", "$2") + `
		from jsonb_to_recordset($1::jsonb) as candidate(id text, projects jsonb)
		where ` + access.SessionClause("candidate.id", "$2")

// readRosterFieldVisibility answers the whole map or an error, never part of a map with the
// error: a roster carries no viewer filter until this read succeeds.
func (s *server) readRosterFieldVisibility(ctx context.Context, viewer model.Viewer, candidates []rosterCandidate) (map[string]bool, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, rosterFieldVisibilityStatement, candidates, access.VisibilityArgument(viewer))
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
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return visible, nil
}

// rosterView confirms marks only for rows admitted by the viewer's session access clause.
// Display reads omit unavailable marks; a claim write makes its own authoritative read.
type rosterView struct {
	server *server
	ctx    context.Context
	marks  context.Context
	cancel context.CancelFunc
}

func (v *rosterView) close() {
	if v.cancel != nil {
		v.cancel()
	}
}

func (v *rosterView) confirm(id, state, owner string) bool {
	if state != envoy.StateSuspended {
		return true
	}
	read := v.server.deps.ReadMark
	if owner == "" || read == nil || len(v.server.deps.MarkOwners) == 0 {
		return false
	}
	if v.marks == nil {
		v.marks, v.cancel = v.server.clock().WithTimeout(v.ctx, routeRosterTimeout)
	}
	if v.marks.Err() != nil {
		return false
	}
	reading, err := read(v.marks, owner, id)
	if err != nil {
		return false
	}
	standing, _ := reading.Judge(v.server.deps.MarkOwners)
	return standing == marks.Stands
}

func projectsNamedByRole(claim string) []string {
	project, role := contracts.ParseRoleClaimKey(claim)
	named := []string{project, contracts.RoleProject(role)}
	if _, issue, _, ok := legionclaim.CutClaimToken(role); ok {
		if project, ok := contracts.IssueProject(issue); ok {
			named = append(named, project)
		}
	}
	return slices.DeleteFunc(named, func(project string) bool { return project == contracts.NoProject })
}

func (s *server) withoutHiddenRoles(ctx context.Context, sessions []envoy.Session) ([]envoy.Session, error) {
	viewer, err := s.requestViewer(ctx)
	if err != nil || viewer.All || !viewer.AnyPrivate {
		return sessions, err
	}
	var projects []string
	for _, session := range sessions {
		for _, role := range session.Roles {
			for _, project := range projectsNamedByRole(role) {
				if !slices.Contains(projects, project) {
					projects = append(projects, project)
				}
			}
		}
	}
	if len(projects) == 0 {
		return sessions, nil
	}
	rows, err := s.deps.Store.Pool.Query(ctx, `select named.key from unnest($1::text[]) named(key) where not `+
		access.RoleProjectClause("named.key", "$2"), projects, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, fmt.Errorf("read which roles name a hidden project: %w", err)
	}
	hidden, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which roles name a hidden project: %w", err)
	}
	if len(hidden) == 0 {
		return sessions, nil
	}
	shown := slices.Clone(sessions)
	for index := range shown {
		shown[index].Roles = slices.DeleteFunc(slices.Clone(shown[index].Roles), func(role string) bool {
			return slices.ContainsFunc(projectsNamedByRole(role), func(project string) bool { return slices.Contains(hidden, project) })
		})
	}
	return shown, nil
}

const agentRosterScope = "Project-based visibility fails closed while private projects exist and the session-project " +
	"backfill is unfinished. A signed-in person can still see their own session when a fresh, trusted pod binding " +
	"matches it and there is no project evidence for the session. A stored session owner takes precedence over " +
	"the owner attested by the pod."

type rosterVisibility struct {
	seen       map[string]bool
	owned      map[string]bool // seen only through the viewer's own pod binding
	bindings   map[string]podview.Binding
	bindingErr error
}

func (s *server) agentRosterVisibility(ctx context.Context, ids []string, withPods bool) (rosterVisibility, error) {
	viewer, err := s.requestViewer(ctx)
	if err != nil {
		return rosterVisibility{}, err
	}
	seen, err := s.projectVisibleSessions(ctx, ids, viewer)
	if err != nil {
		return rosterVisibility{}, err
	}
	result := rosterVisibility{seen: seen, owned: map[string]bool{}}
	canOwn := viewer.Person != "" && viewer.Session == "" && !access.SeesEveryRow(viewer) && len(seen) < len(ids)
	if s.deps.PodView == nil || !canOwn && (!withPods || len(seen) == 0) {
		return result, nil
	}
	result.bindings, result.bindingErr = s.deps.PodView.Bindings(ctx)
	if result.bindingErr != nil {
		if !errors.Is(result.bindingErr, podview.ErrNoLocations) {
			s.log().WarnContext(ctx, "dispatch: cannot read the recorded pod bindings", "error", result.bindingErr)
		}
		return result, nil
	}
	if canOwn {
		if err := s.addOwnedPodSessions(ctx, viewer, ids, result); err != nil {
			return rosterVisibility{}, err
		}
	}
	return result, nil
}

func (s *server) projectVisibleSessions(ctx context.Context, ids []string, viewer model.Viewer) (map[string]bool, error) {
	seen := make(map[string]bool, len(ids))
	if access.SeesEveryRow(viewer) || len(ids) == 0 {
		for _, id := range ids {
			seen[id] = true
		}
		return seen, nil
	}
	rows, err := s.deps.Store.Pool.Query(ctx, access.RosterSessionsSQL, ids, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, fmt.Errorf("query the sessions the caller sees: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan a session the caller sees: %w", err)
		}
		seen[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate the sessions the caller sees: %w", err)
	}
	return seen, nil
}

const ownedPodSessionsStatement = `select listed.id
	from unnest($1::text[], $2::text[]) as listed (id, pod_owner)
	where not exists (select from session_projects where session_id = listed.id)
		and not exists (select from session_reached_projects where session_id = listed.id)
		and coalesce((select projects->listed.id from route_roster_session_projects where id = true), '[]'::jsonb) = '[]'::jsonb
		and coalesce((select bool_and(login = $3) from session_owners where session_id = listed.id), listed.pod_owner = $3)`

func (s *server) addOwnedPodSessions(ctx context.Context, viewer model.Viewer, ids []string, visibility rosterVisibility) error {
	var candidates, owners []string
	for _, id := range ids {
		if binding, ok := visibility.bindings[id]; ok && !visibility.seen[id] {
			candidates = append(candidates, id)
			owners = append(owners, binding.Owner)
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	rows, err := s.deps.Store.Pool.Query(ctx, ownedPodSessionsStatement, candidates, owners, viewer.Person)
	if err != nil {
		return fmt.Errorf("query the caller's unprojected pod sessions: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return fmt.Errorf("scan a caller's unprojected pod session: %w", err)
		}
		visibility.seen[id] = true
		visibility.owned[id] = true
	}
	return rows.Err()
}

// shownRosterRows keeps the roster rows the viewer may see with their current fields. The
// session's identity must pass agentRosterVisibility. The row's verified projects must pass
// access.RosterFieldsClause, except for the viewer's own pod session while its registration names
// no project (agentRosterScope). A suspended row's mark must still stand under its owner.
func (s *server) shownRosterRows(r *http.Request, sessions []envoy.Session) ([]envoy.Session, error) {
	ids := make([]string, len(sessions))
	for index, session := range sessions {
		ids[index] = session.SessionID
	}
	visibility, err := s.agentRosterVisibility(r.Context(), ids, false)
	if err != nil {
		return nil, err
	}
	admitted := slices.DeleteFunc(slices.Clone(sessions), func(session envoy.Session) bool { return !visibility.seen[session.SessionID] })
	fields, err := s.rosterFieldsVisible(r.Context(), rosterCandidates(admitted))
	if err != nil {
		return nil, err
	}
	view := rosterView{server: s, ctx: r.Context()}
	defer view.close()
	return slices.DeleteFunc(admitted, func(session envoy.Session) bool {
		ownUnprojected := visibility.owned[session.SessionID] && session.Projects == nil
		return !fields[session.SessionID] && !ownUnprojected || !view.confirm(session.SessionID, session.State, session.Owner)
	}), nil
}

// rosterFieldsVisible applies access.RosterFieldsClause to rows whose identity the viewer already sees.
func (s *server) rosterFieldsVisible(ctx context.Context, candidates []rosterCandidate) (map[string]bool, error) {
	if len(candidates) == 0 {
		return nil, nil
	}
	viewer, err := s.requestViewer(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.deps.Store.Pool.Query(ctx, `select candidate.id
		from jsonb_to_recordset($1::jsonb) as candidate(id text, projects jsonb)
		where `+access.RosterFieldsClause("candidate.id", "candidate.projects", "$2"), candidates, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, fmt.Errorf("query the roster rows whose fields the caller sees: %w", err)
	}
	defer rows.Close()
	visible := make(map[string]bool, len(candidates))
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan a roster row whose fields the caller sees: %w", err)
		}
		visible[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate the roster rows whose fields the caller sees: %w", err)
	}
	return visible, nil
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
	query := v2Query[agentStatesQuery](r)
	if err := checkAgentStatesQuery(query); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	sessions, ok := s.rosterSessions(w, r)
	if !ok {
		return
	}
	sessions, err := s.withoutHiddenRoles(r.Context(), sessions)
	if err != nil {
		s.writeHandlerError(w, r, err)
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
	var matched []envoy.Session
	for _, session := range sessions {
		if _, named := ids[session.SessionID]; !named && !slices.ContainsFunc(session.Roles, holdsNamedRole) {
			continue
		}
		matched = append(matched, session)
	}
	shown, err := s.shownRosterRows(r, matched)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	rows := []agentStateRow{}
	for _, session := range shown {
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
