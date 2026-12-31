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
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/podview"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

func (s *server) agentOpenAskCounts(ctx context.Context, sessionIDs []string) (map[string]int, error) {
	rows, err := s.Deps.Store.Pool.Query(ctx, `
		select a.author->>'id', count(*)::int
		from `+askrows.Unchecked(askrows.Author, askrows.RowOpen, askrows.IssueOpen)+` a
		where a.row_open
			and a.author->>'kind' = 'session'
			and a.author->>'id' = any($1::text[])
			and a.issue_open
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
	rows, err := s.Deps.Store.Pool.Query(ctx, agentLastActivityQuery, sessionIDs)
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
	core.WriteJSON(w, http.StatusOK, rows)
}

func (s *server) agentRows(w http.ResponseWriter, r *http.Request) ([]core.AgentResponse, bool) {
	listed, ok := s.rosterSessions(w, r)
	if !ok {
		return nil, false
	}
	if len(listed) == 0 {
		return []core.AgentResponse{}, true
	}
	listedIDs := make([]string, len(listed))
	for index, session := range listed {
		listedIDs[index] = session.SessionID
	}
	visibility, err := s.agentRosterVisibility(r.Context(), listedIDs, false)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, false
	}
	sessions := slices.DeleteFunc(slices.Clone(listed), func(session envoy.Session) bool { return !visibility.seen[session.SessionID] })
	if len(sessions) == 0 {
		return []core.AgentResponse{}, true
	}
	if sessions, err = s.withoutHiddenRoles(r.Context(), sessions); err != nil {
		s.WriteHandlerError(w, r, err)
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
		s.WriteHandlerError(w, r, err)
		return nil, false
	}
	activity, err := s.agentLastActivity(r.Context(), sessionIDs)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, false
	}

	rows := make([]core.AgentResponse, 0, len(sessions))
	for _, session := range sessions {
		var lastActivity *string
		if createdAt, ok := activity[session.SessionID]; ok {
			lastActivity = apiform.TimestampPtr(&createdAt)
		}
		session.Host = cmp.Or(session.Host, session.MachineID)
		rows = append(rows, core.AgentResponse{
			Session:      session,
			OpenAsks:     openAsks[session.SessionID],
			LastActivity: lastActivity,
		})
	}
	return rows, true
}

func (s *server) rosterSessions(w http.ResponseWriter, r *http.Request) ([]envoy.Session, bool) {
	if s.Deps.Envoy == nil {
		core.WriteError(w, r, apicode.EnvoyUnavailable, "ENVOY_URL is not configured")
		return nil, false
	}

	roster, err := s.ReadRouteRoster(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, false
	}
	if !roster.Answered && s.Lifetime.Err() != nil {
		roster = s.ListRouteRoster(r.Context())
	}
	if !roster.Answered {
		if roster.Reason == model.RouteReasonRefilling {
			core.WriteEnvoyRefilling(w, r, roster.RetryAfter)
			return nil, false
		}
		s.WriteEnvoyError(w, r, roster.Err)
		return nil, false
	}
	return roster.Sessions, true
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
	viewer, err := s.RequestViewer(ctx)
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
	defer core.AuthTimeOf(ctx).Span()()
	rows, err := s.Deps.Store.Pool.Query(ctx, `select named.key from unnest($1::text[]) named(key) where not `+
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
	bindings   map[string]podview.Binding
	bindingErr error
}

func (s *server) agentRosterVisibility(ctx context.Context, ids []string, withPods bool) (rosterVisibility, error) {
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return rosterVisibility{}, err
	}
	seen, err := projectVisibleSessions(ctx, s.Deps.Store.Pool, ids, viewer)
	if err != nil {
		return rosterVisibility{}, err
	}
	result := rosterVisibility{seen: seen}
	canOwn := viewer.Person != "" && viewer.Session == "" && !access.SeesEveryRow(viewer) && len(seen) < len(ids)
	answersWithPods := withPods && len(seen) > 0
	if s.Deps.PodView == nil || !canOwn && !answersWithPods {
		return result, nil
	}
	var timed *core.AuthTime
	if !answersWithPods {
		timed = core.AuthTimeOf(ctx)
	}
	stop := timed.Span()
	result.bindings, result.bindingErr = s.Deps.PodView.Bindings(ctx)
	stop()
	if result.bindingErr != nil {
		if !errors.Is(result.bindingErr, podview.ErrNoLocations) {
			s.Log().WarnContext(ctx, "dispatch: cannot read the recorded pod bindings",
				append([]any{"operation", core.RouteName(ctx)}, apirefusal.LogFields(result.bindingErr)...)...)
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

func seenSessionTitles(ctx context.Context, q core.Queryer, ids []string) (map[string]string, error) {
	if viewer, held := core.ViewerFrom(ctx); held {
		seen, err := projectVisibleSessions(ctx, q, ids, viewer)
		if err != nil {
			return nil, err
		}
		ids = slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return !seen[id] })
	}
	return delivery.ResolveSessionTitles(ctx, q, ids)
}

func projectVisibleSessions(ctx context.Context, q core.Queryer, ids []string, viewer model.Viewer) (map[string]bool, error) {
	seen := make(map[string]bool, len(ids))
	if access.SeesEveryRow(viewer) || len(ids) == 0 {
		for _, id := range ids {
			seen[id] = true
		}
		return seen, nil
	}
	defer core.AuthTimeOf(ctx).Span()()
	rows, err := q.Query(asof.WithoutCut(ctx), access.RosterSessionsSQL, ids, access.VisibilityArgument(viewer))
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
	defer core.AuthTimeOf(ctx).Span()()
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
	rows, err := s.Deps.Store.Pool.Query(ctx, ownedPodSessionsStatement, candidates, owners, viewer.Person)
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
	}
	return rows.Err()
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
	State        string   `json:"state" enum:"live,unresponsive"`
	LastSeen     *int64   `json:"last_seen"`
}

type agentStatesQuery struct {
	core.PageQuery `dispatch:"private"`
	ID             []string `query:"id"`
	Role           []string `query:"role"`
}

func (s *server) listAgentStates(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[agentStatesQuery](r)
	if err := checkAgentStatesQuery(query); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	sessions, ok := s.rosterSessions(w, r)
	if !ok {
		return
	}
	sessions, err := s.withoutHiddenRoles(r.Context(), sessions)
	if err != nil {
		s.WriteHandlerError(w, r, err)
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
	var matched []envoy.Session
	for _, session := range sessions {
		if _, named := ids[session.SessionID]; !named && !slices.ContainsFunc(session.Roles, holdsNamedRole) {
			continue
		}
		matched = append(matched, session)
	}
	matchedIDs := make([]string, len(matched))
	for index, session := range matched {
		matchedIDs[index] = session.SessionID
	}
	visibility, err := s.agentRosterVisibility(r.Context(), matchedIDs, false)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	for _, session := range matched {
		if !visibility.seen[session.SessionID] {
			continue
		}
		row := agentStateRow{
			SessionID: session.SessionID, Title: session.Title, Dir: session.Dir, MachineID: session.MachineID,
			Host: cmp.Or(session.Host, session.MachineID), MachineLabel: session.MachineLabel, Roles: session.Roles,
			Capabilities: session.Capabilities, State: session.State,
		}
		if session.State != envoy.StateLive {
			row.LastSeen = &session.LastSeen
		}
		rows = append(rows, row)
	}
	slices.SortFunc(rows, func(left, right agentStateRow) int { return strings.Compare(left.SessionID, right.SessionID) })
	core.WriteJSON(w, http.StatusOK, core.PageOf(rows, query.PageQuery))
}

func checkAgentStatesQuery(query agentStatesQuery) error {
	switch named := len(query.ID) + len(query.Role); {
	case named == 0:
		return core.Errorf(apicode.InvalidQuery,
			"id or role is required: name each session a page draws in an id parameter of its own and each role in a "+
				"role parameter of its own, 1 to %d values in all", contracts.KnownSessionsMax)
	case named > contracts.KnownSessionsMax:
		return core.Errorf(apicode.InvalidQuery,
			"id and role name at most %d values in all (%d named)", contracts.KnownSessionsMax, named)
	}
	for _, parameter := range []struct {
		key    string
		values []string
	}{{"id", query.ID}, {"role", query.Role}} {
		for _, value := range parameter.values {
			switch {
			case value == "":
				return core.Errorf(apicode.InvalidQuery, "%s holds an empty value", parameter.key)
			case len(value) > core.KnownSessionIDMax:
				return core.Errorf(apicode.InvalidQuery,
					"%s names a value of %d bytes, and no reference in text names one longer than %d",
					parameter.key, len(value), core.KnownSessionIDMax)
			}
		}
	}
	return nil
}
