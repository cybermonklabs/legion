package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/podview"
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

const agentActivityQuery = `
		select k.session_id, k.open_asks, k.last_activity
		from agent_activity k
		where k.session_id = any($1::text[])
	`

type agentActivity struct {
	openAsks     int
	lastActivity *time.Time
}

func agentAnswerRow(session envoy.Session, kept agentActivity) core.AgentResponse {
	return core.AgentResponse{Session: core.HostedSession(session), OpenAsks: kept.openAsks, LastActivity: apiform.TimestampPtr(kept.lastActivity)}
}

func (s *server) listAgents(w http.ResponseWriter, r *http.Request) {
	roster, ok := s.agentsRoster(w, r, false)
	if !ok {
		return
	}
	if len(roster.Sessions) == 0 {
		core.WriteJSON(w, http.StatusOK, []core.AgentResponse{})
		return
	}
	listing := roster.Listing
	if err := listing.Built(roster.Sessions); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	seen, err := s.seenListedSessions(r.Context(), listing)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	activity, err := s.readListedActivity(r.Context(), listing, seen)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	hidden, err := s.hiddenRoleProjects(r.Context(), roster)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	shorter, err := listing.WithoutRolesNaming(roster.Sessions, hidden, seen)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	listing.Write(w, activity, seen, shorter)
}

func (s *server) agentsRoster(w http.ResponseWriter, r *http.Request, keep bool) (core.RouteRoster, bool) {
	if s.Deps.Envoy == nil {
		core.WriteError(w, r, apicode.EnvoyUnavailable, "ENVOY_URL is not configured")
		return core.RouteRoster{}, false
	}

	ownFetch := func() (core.RouteRoster, error) {
		if keep {
			return s.FetchAndStoreRouteRoster(r.Context())
		}
		return s.ListRouteRoster(r.Context()), nil
	}
	var roster core.RouteRoster
	var err error
	switch {
	case s.Deps.ListenerRosterUncached:
		started := time.Now()
		roster, err = ownFetch()
		accesslog.TimingOf(r.Context()).AddRosterWait(time.Since(started))
	case keep:
		roster, err = s.ReadRouteRosterState(r.Context())
	default:
		roster, err = s.ReadRouteRoster(r.Context())
	}
	if err == nil && !roster.Answered && s.Lifetime.Err() != nil {
		roster, err = ownFetch()
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return core.RouteRoster{}, false
	}
	if !roster.Answered {
		if roster.Reason == model.RouteReasonRefilling {
			core.WriteEnvoyRefilling(w, r, roster.RetryAfter)
			return core.RouteRoster{}, false
		}
		s.WriteEnvoyError(w, r, roster.Err)
		return core.RouteRoster{}, false
	}
	if roster.Listing == nil {
		roster.Listing = &core.AgentsListing{}
	}
	return roster, true
}

func (s *server) projectsHiddenFrom(ctx context.Context, viewer model.Viewer, projects []string) ([]string, error) {
	if len(projects) == 0 {
		return nil, nil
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
	return hidden, nil
}

func (s *server) withoutHiddenRoles(ctx context.Context, sessions []envoy.Session) ([]envoy.Session, error) {
	viewer, err := s.RequestViewer(ctx)
	if err != nil || viewer.All || !viewer.AnyPrivate {
		return sessions, err
	}
	hidden, err := s.projectsHiddenFrom(ctx, viewer, slices.Sorted(maps.Keys(core.SessionsByRoleProject(sessions))))
	if err != nil || len(hidden) == 0 {
		return sessions, err
	}
	shown := slices.Clone(sessions)
	for index := range shown {
		shown[index].Roles = core.RolesNamingNoneOf(shown[index].Roles, hidden)
	}
	return shown, nil
}

func (s *server) hiddenRoleProjects(ctx context.Context, roster core.RouteRoster) ([]string, error) {
	viewer, err := s.RequestViewer(ctx)
	if err != nil || viewer.All || !viewer.AnyPrivate {
		return nil, err
	}
	return s.projectsHiddenFrom(ctx, viewer, slices.Sorted(maps.Keys(roster.Listing.RoleProjects(roster.Sessions))))
}

func (s *server) seenListedSessions(ctx context.Context, listing *core.AgentsListing) ([]bool, error) {
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return nil, err
	}
	if access.SeesEveryRow(viewer) {
		return nil, nil
	}
	visibility, err := s.agentRosterVisibility(ctx, listing.IDs, false)
	if err != nil {
		return nil, err
	}
	seen := make([]bool, len(listing.IDs))
	for slot, id := range listing.IDs {
		seen[slot] = visibility.seen[id]
	}
	return seen, nil
}

func (s *server) liveAgentActivity(ctx context.Context, sessionIDs []string) (map[string]agentActivity, error) {
	openAsks, err := s.agentOpenAskCounts(ctx, sessionIDs)
	if err != nil {
		return nil, err
	}
	lastActivity, err := s.agentLastActivity(ctx, sessionIDs)
	if err != nil {
		return nil, err
	}
	live := make(map[string]agentActivity, len(sessionIDs))
	for _, id := range sessionIDs {
		activity := agentActivity{openAsks: openAsks[id]}
		if at, active := lastActivity[id]; active {
			activity.lastActivity = &at
		}
		live[id] = activity
	}
	return live, nil
}

func (s *server) seenListedActivity(ctx context.Context, listing *core.AgentsListing, seen []bool) ([]core.ListedActivity, error) {
	ids := make([]string, 0, len(listing.IDs))
	for slot, id := range listing.IDs {
		if seen[slot] {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	live, err := s.liveAgentActivity(ctx, ids)
	if err != nil {
		return nil, err
	}
	activity := make([]core.ListedActivity, len(listing.IDs))
	for _, id := range ids {
		listed := core.ListedActivity{OpenAsks: live[id].openAsks}
		if at := live[id].lastActivity; at != nil {
			listed.LastActivity, listed.Active = *at, true
		}
		activity[listing.Slots[id]] = listed
	}
	return activity, nil
}

func (s *server) readListedActivity(ctx context.Context, listing *core.AgentsListing, seen []bool) ([]core.ListedActivity, error) {
	if seen != nil {
		return s.seenListedActivity(ctx, listing, seen)
	}
	rows, err := s.Deps.Store.Pool.Query(ctx, agentActivityQuery, listing.IDs)
	if err != nil {
		return nil, fmt.Errorf("query agent activity: %w", err)
	}
	defer rows.Close()

	activity := make([]core.ListedActivity, len(listing.IDs))
	var sessionID pgtype.DriverBytes
	var openAsks int
	var lastActivity pgtype.Timestamptz
	for rows.Next() {
		if err := rows.Scan(&sessionID, &openAsks, &lastActivity); err != nil {
			return nil, fmt.Errorf("scan agent activity: %w", err)
		}
		slot, listed := listing.Slots[string(sessionID)]
		if !listed {
			continue
		}
		if lastActivity.Valid && lastActivity.InfinityModifier != pgtype.Finite {
			return nil, fmt.Errorf("scan agent activity: the last_activity of session %q is %s", sessionID, lastActivity.InfinityModifier)
		}
		activity[slot] = core.ListedActivity{OpenAsks: openAsks, LastActivity: lastActivity.Time, Active: lastActivity.Valid}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate agent activity: %w", err)
	}
	return activity, nil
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
	seen, err := s.projectVisibleSessions(ctx, ids, viewer)
	if err != nil {
		return rosterVisibility{}, err
	}
	result := rosterVisibility{seen: seen}
	canOwn := viewer.Person != "" && core.CallerAtOwnSignIn(ctx) && !access.SeesEveryRow(viewer) && len(seen) < len(ids)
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

func (s *server) projectVisibleSessions(ctx context.Context, ids []string, viewer model.Viewer) (map[string]bool, error) {
	seen := make(map[string]bool, len(ids))
	if access.SeesEveryRow(viewer) || len(ids) == 0 {
		for _, id := range ids {
			seen[id] = true
		}
		return seen, nil
	}
	defer core.AuthTimeOf(ctx).Span()()
	rows, err := s.Deps.Store.Pool.Query(ctx, access.RosterSessionsSQL, ids, access.VisibilityArgument(viewer))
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

var ownedPodSessionsStatement = ownedPodSessionsSelect("$1", "$2", "$3")

func ownedPodSessionsSelect(ids, owners, person string) string {
	return `select listed.id
	from unnest(` + ids + `::text[], ` + owners + `::text[]) as listed (id, pod_owner)
	where not exists (select from session_projects where session_id = listed.id)
		and not exists (select from session_reached_projects where session_id = listed.id)
		and coalesce(((select projects || '{}'::jsonb from route_roster_session_projects where id = true)->listed.id), '[]'::jsonb) = '[]'::jsonb
		and coalesce((select bool_and(login = ` + person + `) from session_owners where session_id = listed.id), listed.pod_owner = ` + person + `)`
}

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

type agentsSeen struct {
	viewer    []byte
	podIDs    []string
	podOwners []string
	person    string
}

func agentsSeenIDs(first int) string {
	viewer := fmt.Sprintf("$%d", first)
	return `select visible.id from (` +
		access.RosterSessions(access.RosterSessionCandidates(viewer), viewer) +
		`) visible union ` +
		ownedPodSessionsSelect(fmt.Sprintf("$%d", first+1), fmt.Sprintf("$%d", first+2), fmt.Sprintf("$%d", first+3))
}

func (s *server) agentsPageSeen(ctx context.Context) (*agentsSeen, error) {
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return nil, err
	}
	if access.SeesEveryRow(viewer) {
		return nil, nil
	}
	seen := &agentsSeen{viewer: access.VisibilityArgument(viewer), podIDs: []string{}, podOwners: []string{}}
	if viewer.Person == "" || !core.CallerAtOwnSignIn(ctx) || s.Deps.PodView == nil {
		return seen, nil
	}
	stop := core.AuthTimeOf(ctx).Span()
	bindings, err := s.Deps.PodView.Bindings(ctx)
	stop()
	if err != nil {
		if !errors.Is(err, podview.ErrNoLocations) {
			s.Log().WarnContext(ctx, "dispatch: cannot read the recorded pod bindings", "error", err)
		}
		return seen, nil
	}
	seen.person = viewer.Person
	for id, binding := range bindings {
		seen.podIDs = append(seen.podIDs, id)
		seen.podOwners = append(seen.podOwners, binding.Owner)
	}
	return seen, nil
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
	roster, ok := s.agentsRoster(w, r, false)
	if !ok {
		return
	}
	hidden, err := s.hiddenRoleProjects(r.Context(), roster)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	sessions := roster.Sessions
	ids := make(map[string]struct{}, len(query.ID))
	for _, id := range query.ID {
		ids[id] = struct{}{}
	}
	roles := make(map[string]struct{}, len(query.Role))
	for _, role := range query.Role {
		if !core.RoleNamesOneOf(role, hidden) {
			roles[role] = struct{}{}
		}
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
			Host: cmp.Or(session.Host, session.MachineID), MachineLabel: session.MachineLabel, Roles: core.RolesNamingNoneOf(session.Roles, hidden),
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
