package access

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

	"github.com/sjawhar/envoy/internal/dispatch/access"
	apiMoveCore "github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/podview"
)

func (s *Server) agentOpenAskCounts(ctx context.Context, sessionIDs []string) (map[string]int, error) {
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

func (s *Server) agentLastActivity(ctx context.Context, sessionIDs []string) (map[string]time.Time, error) {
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

func (s *Server) listAgents(w http.ResponseWriter, r *http.Request) {
	roster, ok := s.AgentsRoster(w, r, false)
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
	Seen, err := s.seenListedSessions(r.Context(), listing)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	activity, err := s.readListedActivity(r.Context(), listing, Seen)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	hidden, err := s.hiddenRoleProjects(r.Context(), roster)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	shorter, err := listing.WithoutRolesNaming(roster.Sessions, hidden, Seen)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	listing.Write(w, activity, Seen, shorter)
}

func (s *Server) projectsHiddenFrom(ctx context.Context, viewer model.Viewer, projects []string) ([]string, error) {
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

func (s *Server) withoutHiddenRoles(ctx context.Context, sessions []envoy.Session) ([]envoy.Session, error) {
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

func (s *Server) hiddenRoleProjects(ctx context.Context, roster core.RouteRoster) ([]string, error) {
	viewer, err := s.RequestViewer(ctx)
	if err != nil || viewer.All || !viewer.AnyPrivate {
		return nil, err
	}
	return s.projectsHiddenFrom(ctx, viewer, slices.Sorted(maps.Keys(roster.Listing.RoleProjects(roster.Sessions))))
}

func (s *Server) seenListedSessions(ctx context.Context, listing *core.AgentsListing) ([]bool, error) {
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return nil, err
	}
	if access.SeesEveryRow(viewer) {
		return nil, nil
	}
	visibility, err := s.AgentRosterVisibility(ctx, listing.IDs, false)
	if err != nil {
		return nil, err
	}
	Seen := make([]bool, len(listing.IDs))
	for slot, id := range listing.IDs {
		Seen[slot] = visibility.Seen[id]
	}
	return Seen, nil
}

func (s *Server) liveAgentActivity(ctx context.Context, sessionIDs []string) (map[string]agentActivity, error) {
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

func (s *Server) seenListedActivity(ctx context.Context, listing *core.AgentsListing, Seen []bool) ([]core.ListedActivity, error) {
	ids := make([]string, 0, len(listing.IDs))
	for slot, id := range listing.IDs {
		if Seen[slot] {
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

func (s *Server) readListedActivity(ctx context.Context, listing *core.AgentsListing, Seen []bool) ([]core.ListedActivity, error) {
	if Seen != nil {
		return s.seenListedActivity(ctx, listing, Seen)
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
		apiMoveCore.OwnedPodSessionsSelect(fmt.Sprintf("$%d", first+1), fmt.Sprintf("$%d", first+2), fmt.Sprintf("$%d", first+3))
}

func (s *Server) agentsPageSeen(ctx context.Context) (*agentsSeen, error) {
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return nil, err
	}
	if access.SeesEveryRow(viewer) {
		return nil, nil
	}
	Seen := &agentsSeen{viewer: access.VisibilityArgument(viewer), podIDs: []string{}, podOwners: []string{}}
	if viewer.Person == "" || viewer.Session != "" || s.Deps.PodView == nil {
		return Seen, nil
	}
	stop := core.AuthTimeOf(ctx).Span()
	bindings, err := s.Deps.PodView.Bindings(ctx)
	stop()
	if err != nil {
		if !errors.Is(err, podview.ErrNoLocations) {
			s.Log().WarnContext(ctx, "dispatch: cannot read the recorded pod bindings", "error", err)
		}
		return Seen, nil
	}
	Seen.person = viewer.Person
	for id, binding := range bindings {
		Seen.podIDs = append(Seen.podIDs, id)
		Seen.podOwners = append(Seen.podOwners, binding.Owner)
	}
	return Seen, nil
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

func (s *Server) listAgentStates(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[core.AgentStatesQuery](r)
	if err := core.CheckAgentStatesQuery(query); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	roster, ok := s.AgentsRoster(w, r, false)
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
	visibility, err := s.AgentRosterVisibility(r.Context(), matchedIDs, false)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	for _, session := range matched {
		if !visibility.Seen[session.SessionID] {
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
