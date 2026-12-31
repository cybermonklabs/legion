package access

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

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	askrows "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/rows"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/envoy"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/apiform"

	"github.com/cybermonklabs/legion/packages/envoy/internal/legionclaim"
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

func (s *Server) listAgents(w http.ResponseWriter, r *http.Request) {
	rows, ok := s.agentRows(w, r)
	if !ok {
		return
	}
	core.WriteJSON(w, http.StatusOK, rows)
}

func (s *Server) agentRows(w http.ResponseWriter, r *http.Request) ([]core.AgentResponse, bool) {
	listed, ok := s.RosterSessions(w, r)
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
	visibility, err := s.AgentRosterVisibility(r.Context(), listedIDs, false)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, false
	}
	sessions := slices.DeleteFunc(slices.Clone(listed), func(session envoy.Session) bool { return !visibility.Seen[session.SessionID] })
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

func (s *Server) withoutHiddenRoles(ctx context.Context, sessions []envoy.Session) ([]envoy.Session, error) {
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
	sessions, ok := s.RosterSessions(w, r)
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
