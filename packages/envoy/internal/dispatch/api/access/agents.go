package access

import (
	"cmp"
	"context"

	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"

	"github.com/sjawhar/envoy/internal/legionclaim"
)

const agentOpenAsksViewer = "(select arg from ask_visibility)"

var agentOpenAsksQuery = `
		with ask_visibility as materialized (select ` + access.ResolveArgumentSQL("$2") + ` as arg)
		select a.author->>'id', count(*)::int
		from ` + askrows.Seen(agentOpenAsksViewer, askrows.Author, askrows.RowOpen, askrows.IssueOpen) + ` a
		where a.row_open
			and a.author->>'kind' = 'session'
			and a.author->>'id' = any($1::text[])
			and a.issue_open
		group by a.author->>'id'
	`

func (s *Server) agentOpenAskCounts(ctx context.Context, sessionIDs []string) (map[string]int, error) {
	credential, err := core.CredentialArgumentIn(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.Deps.Store.Pool.Query(ctx, agentOpenAsksQuery, sessionIDs, credential)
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

var newestHeartbeatFirst = core.QuerySort{Field: "last_seen", Descending: true}

func (s *Server) listAgents(w http.ResponseWriter, r *http.Request) {
	roster, ok := s.AnsweredRoster(w, r)
	if !ok {
		return
	}
	sessionIDs, err := s.SeenAgents(r.Context(), w, roster, newestHeartbeatFirst)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	rows, err := s.AgentRows(r.Context(), roster, sessionIDs)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, rows)
}

func (s *Server) SeenAgents(ctx context.Context, w http.ResponseWriter, roster core.RouteRoster, order core.QuerySort) ([]string, error) {
	sessionIDs := roster.SessionIDsIn(order)
	if len(sessionIDs) == 0 {
		return nil, nil
	}
	visibility, err := s.AgentRosterVisibility(ctx, w, sessionIDs, false)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(sessionIDs, func(sessionID string) bool { return !visibility.Seen[sessionID] }), nil
}

// NamedAgents answers the sessions that ids name or that hold one of roles, each once, where the caller
// of ctx sees them: those of the roster, newest heartbeat first, then those that only Dispatch's own
// records hold, by id.
func (s *Server) NamedAgents(ctx context.Context, w http.ResponseWriter, roster core.RouteRoster, ids, roles []string, withPods bool) ([]string, core.RosterVisibility, error) {
	named, unlisted := make(map[string]bool, len(ids)), []string{}
	for _, id := range ids {
		if !named[id] && !roster.Lists(id) {
			unlisted = append(unlisted, id)
		}
		named[id] = true
	}
	holdsNamedRole := func(session envoy.Session) bool {
		return slices.ContainsFunc(session.Roles, func(role string) bool { return slices.Contains(roles, role) })
	}
	var holders []envoy.Session
	for _, session := range roster.Sessions {
		if holdsNamedRole(session) {
			holders = append(holders, session)
		}
	}
	holders, err := s.withoutHiddenRoles(ctx, holders)
	if err != nil {
		return nil, core.RosterVisibility{}, err
	}
	for _, session := range holders {
		if holdsNamedRole(session) {
			named[session.SessionID] = true
		}
	}
	recorded, err := s.recordedSessions(ctx, unlisted)
	if err != nil {
		return nil, core.RosterVisibility{}, err
	}
	found := append(slices.DeleteFunc(roster.SessionIDsIn(newestHeartbeatFirst), func(id string) bool { return !named[id] }), recorded...)
	visibility, err := s.AgentRosterVisibility(ctx, w, found, withPods)
	if err != nil {
		return nil, core.RosterVisibility{}, err
	}
	return slices.DeleteFunc(found, func(id string) bool { return !visibility.Seen[id] }), visibility, nil
}

// sessionsTold answers the session of each id, in the order of ids. One that the roster does not list
// has ended, unless the listener gave no roster to tell by.
func (s *Server) sessionsTold(ctx context.Context, roster core.RouteRoster, ids []string) ([]envoy.Session, error) {
	listed := roster.SessionsOf(ids)
	if len(listed) == len(ids) {
		return listed, nil
	}
	titles, err := s.SeenSessionTitles(ctx, s.Database(), slices.DeleteFunc(slices.Clone(ids), roster.Lists))
	if err != nil {
		return nil, fmt.Errorf("read the titles of sessions that are not listed: %w", err)
	}
	state := envoy.StateGone
	if !roster.Answered {
		state = model.ClaimHolderUnknown
	}
	told := make([]envoy.Session, 0, len(ids))
	for _, id := range ids {
		if roster.Lists(id) {
			told, listed = append(told, listed[0]), listed[1:]
			continue
		}
		told = append(told, envoy.Session{SessionID: id, Title: titles[id], Roles: []string{}, Capabilities: []string{}, State: state})
	}
	return told, nil
}

func (s *Server) AgentRows(ctx context.Context, roster core.RouteRoster, sessionIDs []string) ([]core.AgentResponse, error) {
	if len(sessionIDs) == 0 {
		return []core.AgentResponse{}, nil
	}
	sessions, err := s.sessionsTold(ctx, roster, sessionIDs)
	if err != nil {
		return nil, err
	}
	sessions, err = s.withoutHiddenRoles(ctx, sessions)
	if err != nil {
		return nil, err
	}
	openAsks, err := s.agentOpenAskCounts(ctx, sessionIDs)
	if err != nil {
		return nil, err
	}
	activity, err := s.agentLastActivity(ctx, sessionIDs)
	if err != nil {
		return nil, err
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
	return rows, nil
}

func (s *Server) withoutHiddenRoles(ctx context.Context, sessions []envoy.Session) ([]envoy.Session, error) {
	viewer, err := s.RequestViewer(ctx)
	if err != nil || viewer.All || !viewer.AnyPrivate {
		return sessions, err
	}
	var projects []string
	for _, session := range sessions {
		for _, role := range session.Roles {
			for _, project := range legionclaim.RoleProjects(role) {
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
			return slices.ContainsFunc(legionclaim.RoleProjects(role), func(project string) bool { return slices.Contains(hidden, project) })
		})
	}
	return shown, nil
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
	roster, ok := s.AnsweredRoster(w, r)
	if !ok {
		return
	}
	sessions, err := s.withoutHiddenRoles(r.Context(), roster.Sessions)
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
	visibility, err := s.AgentRosterVisibility(r.Context(), w, matchedIDs, false)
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
