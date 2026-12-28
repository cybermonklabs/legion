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
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/podview"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

type agentResponse struct {
	envoy.Session
	OpenAsks     int     `json:"open_asks"`
	LastActivity *string `json:"last_activity"`
}

func (s *server) agentOpenAskCounts(ctx context.Context, sessionIDs []string) (map[string]int, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select a.author->>'id', count(*)::int
		from asks a
		left join issues i on i.key = a.issue_key
		where a.state = 'open'
			and a.id = any(array(select found.id from public.dispatch_session_ask_keys($1::text[]) found))
			and (a.issue_key is null or i.key is not null and i.closed_at is null)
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
		select e.actor->>'id', e.created_at
		from events e
		where e.id = any(array(select found.id from public.dispatch_session_last_event_keys($1::text[]) found))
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
	listedIDs := make([]string, len(listed))
	for index, session := range listed {
		listedIDs[index] = session.SessionID
	}
	visibility, err := s.agentRosterVisibility(r.Context(), listedIDs, false)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return nil, false
	}
	sessions := slices.DeleteFunc(slices.Clone(listed), func(session envoy.Session) bool { return !visibility.seen[session.SessionID] })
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
	if err := s.titleRosterRows(r.Context(), sessions, sessionIDs); err != nil {
		s.writeHandlerError(w, r, err)
		return nil, false
	}

	rows := make([]agentResponse, 0, len(sessions))
	for _, session := range sessions {
		var lastActivity *string
		if createdAt, ok := activity[session.SessionID]; ok {
			lastActivity = timestampPtr(&createdAt)
		}
		session.Host = cmp.Or(session.Host, session.MachineID)
		rows = append(rows, agentResponse{
			Session:      session,
			OpenAsks:     openAsks[session.SessionID],
			LastActivity: lastActivity,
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

func (s *server) titleRosterRows(ctx context.Context, sessions []envoy.Session, ids []string) error {
	titles, err := s.visibleSessionTitles(ctx, ids)
	if err != nil {
		return err
	}
	viewer, err := s.requestViewer(ctx)
	if err != nil {
		return err
	}
	untitled, err := untitledAgents(ctx, s.deps.Store.Pool, viewer, ids)
	if err != nil {
		return err
	}
	for index := range sessions {
		session := &sessions[index]
		if title, held := titles[session.SessionID]; held {
			session.Title = title
		}
		if untitled(session.SessionID) {
			session.Dir, session.TmuxPlace = "", nil
		}
	}
	return nil
}

func (s *server) visibleSessionTitles(ctx context.Context, ids []string) (map[string]string, error) {
	return s.visibleSessionTitlesOn(ctx, s.deps.Store.Pool, ids)
}

func (s *server) visibleSessionTitlesOn(ctx context.Context, q store.Queryer, ids []string) (map[string]string, error) {
	viewer, err := s.requestViewer(ctx)
	if err != nil {
		return nil, err
	}
	_, copying := ctx.Value(contentProtectionKey{}).(*contentProtection)
	if access.SeesEveryRow(viewer) && !copying {
		return nil, nil
	}
	untitled, err := untitledAgents(ctx, q, viewer, ids)
	if err != nil {
		return nil, err
	}
	selected := access.SessionContentClause("listed.id", "$2")
	if copying {
		selected += `, title_source.project_key, title_source.owner, title_source.parties,
			held.project_key, held.owner, held.parties, held.target_project_keys,
			(select entry->>'title' from public.route_roster roster,
				jsonb_array_elements(roster.sessions) entry where entry->>'session_id' = listed.id limit 1)`
	} else {
		selected = `(` + selected + ` or not exists (select from public.agent_sessions kept where kept.id = listed.id))`
	}
	selected += `
		from unnest($1::text[]) listed(id)
		left join lateral public.session_title_readable(listed.id, $2::jsonb) stored on true`
	if copying {
		selected += `
			left join public.session_titles title_source on title_source.session_id = listed.id
				and title_source.title = stored.title
			left join public.agent_sessions held on held.id = listed.id`
	}
	rows, err := q.Query(ctx, `
		select listed.id, stored.present, stored.title, `+selected, ids, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	titles := make(map[string]string, len(ids))
	for rows.Next() {
		var id string
		var present *bool
		var title *string
		var content bool
		var rosterTitle *string
		var titleSource, transcriptSource displaymodel.SearchProtection
		destinations := []any{&id, &present, &title, &content}
		if copying {
			destinations = append(destinations, &titleSource.Project, &titleSource.Owner, &titleSource.Parties,
				&transcriptSource.Project, &transcriptSource.Owner, &transcriptSource.Parties, &transcriptSource.TargetProjectKeys, &rosterTitle)
		}
		if err := rows.Scan(destinations...); err != nil {
			return nil, err
		}
		if access.SeesEveryRow(viewer) {
			if rosterTitle != nil {
				titles[id] = *rosterTitle
			} else {
				titles[id] = ""
			}
			collectContentProtection(ctx, store.SourceOf("agent_sessions", id, transcriptSource))
			continue
		}
		if title == nil && !copying && viewer.Session != "" && id == viewer.Session {
			continue
		}
		if untitled(id) {
			titles[id] = ""
			continue
		}
		if present != nil && *present {
			if title == nil {
				titles[id] = ""
			} else {
				titles[id] = *title
				if copying {
					collectContentProtection(ctx, store.SourceOf("session_titles", id, titleSource))
				}
			}
		} else if !content {
			titles[id] = ""
		} else if copying {
			if rosterTitle != nil {
				titles[id] = *rosterTitle
			} else {
				titles[id] = ""
			}
			collectContentProtection(ctx, store.SourceOf("agent_sessions", id, transcriptSource))
		}
	}
	return titles, rows.Err()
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

const agentRosterScope = "A session's directory identity belongs to its first held project. " +
	"Later credential use does not move that identity. An unplaced session is visible to full members, " +
	"to itself where the credential proves it, and to a limited member only where Dispatch's complete " +
	"record of its use names them alone."

type rosterVisibility struct {
	seen       map[string]bool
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
	result := rosterVisibility{seen: seen}
	if s.deps.PodView == nil || !withPods || len(seen) == 0 {
		return result, nil
	}
	result.bindings, result.bindingErr = s.deps.PodView.Bindings(ctx)
	if result.bindingErr != nil && !errors.Is(result.bindingErr, podview.ErrNoLocations) {
		s.log().WarnContext(ctx, "dispatch: cannot read the recorded pod bindings", "error", result.bindingErr)
	}
	return result, nil
}

func (s *server) projectVisibleSessions(ctx context.Context, ids []string, viewer model.Viewer) (map[string]bool, error) {
	seen, _, err := sessionRows(ctx, s.deps.Store.Pool, ids, viewer)
	return seen, err
}

func sessionRows(ctx context.Context, q store.Queryer, ids []string, viewer model.Viewer) (seen map[string]bool, unrecorded []string, err error) {
	seen = make(map[string]bool, len(ids))
	if access.SeesEveryRow(viewer) || len(ids) == 0 {
		for _, id := range ids {
			seen[id] = true
		}
		return seen, nil, nil
	}
	rows, err := q.Query(ctx, access.RosterSessionsSQL, ids, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, nil, fmt.Errorf("query the sessions the caller sees: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var recorded bool
		if err := rows.Scan(&id, &recorded); err != nil {
			return nil, nil, fmt.Errorf("scan a session the caller sees: %w", err)
		}
		seen[id] = true
		if !recorded {
			unrecorded = append(unrecorded, id)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("iterate the sessions the caller sees: %w", err)
	}
	return seen, unrecorded, nil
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
		s.writeHandlerError(w, r, err)
		return
	}
	if err := s.titleRosterRows(r.Context(), matched, matchedIDs); err != nil {
		s.writeHandlerError(w, r, err)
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
