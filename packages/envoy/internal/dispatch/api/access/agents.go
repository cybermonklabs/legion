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
			where actor->>'kind' = 'session' and actor->>'id' = s.id and type <> 'check_in.reminded'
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
	roster, err := s.ListingRoster(r.Context(), roster)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	ctx, sessionIDs, err := s.SeenAgents(r.Context(), w, roster, newestHeartbeatFirst)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	rows, err := s.AgentRows(ctx, roster, sessionIDs)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, rows)
}

// ListingRoster answers the roster that a list of agents reads for the caller of ctx: roster with the owners' records
// of suspended sessions over its rows, as the caller sees them now (core.RouteRoster.WithSuspended). A roster that is not
// answered stays as it is. Only a list of agents reads the answer; nothing stores it.
func (s *Server) ListingRoster(ctx context.Context, roster core.RouteRoster) (core.RouteRoster, error) {
	if !roster.Answered {
		return roster, nil
	}
	records, err := s.SuspendedRecords(ctx, nil)
	if err != nil {
		return roster, err
	}
	return roster.WithSuspended(records), nil
}

// SeenAgents answers the sessions of roster that the caller of ctx sees with the fields of their rows (shownRosterRows),
// and the context to read their rows with.
func (s *Server) SeenAgents(ctx context.Context, w http.ResponseWriter, roster core.RouteRoster, order core.QuerySort) (context.Context, []string, error) {
	sessionIDs := roster.SessionIDsIn(order)
	if len(sessionIDs) == 0 {
		return ctx, nil, nil
	}
	ctx, visibility, err := s.AgentRowsVisibility(ctx, w, roster, sessionIDs, nil)
	if err != nil {
		return ctx, nil, err
	}
	shown, err := s.ShownAgents(ctx, roster, sessionIDs, visibility)
	return ctx, shown, err
}

// ShownAgents answers those of ids that visibility shows the caller of ctx, in their order: each that roster lists
// only where the caller also sees the fields of its row (shownRosterRows), and each that it does not list. A session
// that an owner's record lists suspended is shown, since the record's own rule decided that (ListingRoster), and one
// whose record the caller does not see is not.
func (s *Server) ShownAgents(ctx context.Context, roster core.RouteRoster, ids []string, visibility core.RosterVisibility) ([]string, error) {
	shown, err := s.shownRosterRows(ctx, roster.SessionsOf(ids), visibility)
	if err != nil {
		return nil, err
	}
	fields := make(map[string]bool, len(shown))
	for _, session := range shown {
		fields[session.SessionID] = true
	}
	return slices.DeleteFunc(slices.Clone(ids), func(id string) bool {
		if _, suspended := roster.SuspendedSince(id); suspended {
			return false
		}
		return roster.Hides(id) || !visibility.Seen[id] || roster.Lists(id) && !fields[id]
	}), nil
}

// shownRosterRows keeps the roster rows the viewer may see with their current fields. The
// session's identity must pass visibility (core.Server.AgentRosterVisibility). The row's verified
// projects must pass access.RosterFieldsClause, except for the viewer's own pod session while its
// registration names no project (core.AgentRosterScope). A suspended row of a listing roster stays:
// the owner's record that made it suspended showed it to the viewer (ListingRoster).
func (s *Server) shownRosterRows(ctx context.Context, sessions []envoy.Session, visibility core.RosterVisibility) ([]envoy.Session, error) {
	suspended := func(session envoy.Session) bool { return session.State == core.AgentStateSuspended }
	admitted := slices.DeleteFunc(slices.Clone(sessions), func(session envoy.Session) bool {
		return !suspended(session) && !visibility.Seen[session.SessionID]
	})
	fields, err := s.rosterFieldsVisible(ctx, rosterCandidates(slices.DeleteFunc(slices.Clone(admitted), suspended)))
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(admitted, func(session envoy.Session) bool {
		ownUnprojected := visibility.Owned[session.SessionID] && session.Projects == nil
		return !suspended(session) && !fields[session.SessionID] && !ownUnprojected
	}), nil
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

var rosterFieldsStatement = `select candidate.id
	from jsonb_to_recordset($1::jsonb) as candidate(id text, projects jsonb)
	where ` + access.RosterFieldsClause("candidate.id", "candidate.projects", "$2")

// rosterFieldsVisible applies access.RosterFieldsClause to rows whose identity the viewer already sees.
func (s *Server) rosterFieldsVisible(ctx context.Context, candidates []rosterCandidate) (map[string]bool, error) {
	if len(candidates) == 0 {
		return nil, nil
	}
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return nil, err
	}
	defer core.AuthTimeOf(ctx).Span()()
	rows, err := s.Database().Query(ctx, rosterFieldsStatement, candidates, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, fmt.Errorf("query the roster rows whose fields the caller sees: %w", err)
	}
	visible := make(map[string]bool, len(candidates))
	var id string
	if _, err := pgx.ForEachRow(rows, []any{&id}, func() error {
		visible[id] = true
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the roster rows whose fields the caller sees: %w", err)
	}
	return visible, nil
}

// NamedSessions answers the sessions that ids name or that hold one of roles, each once: those of the
// roster, newest heartbeat first, then those that only Dispatch's own records hold, by id. Whether the
// caller of ctx sees each is not asked yet (core.Server.AgentRosterVisibility).
func (s *Server) NamedSessions(ctx context.Context, roster core.RouteRoster, ids, roles []string) ([]string, error) {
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
		return nil, err
	}
	for _, session := range holders {
		if holdsNamedRole(session) {
			named[session.SessionID] = true
		}
	}
	recorded, err := s.recordedSessions(ctx, unlisted)
	if err != nil {
		return nil, err
	}
	return append(slices.DeleteFunc(roster.SessionIDsIn(newestHeartbeatFirst), func(id string) bool { return !named[id] }), recorded...), nil
}

// agentStateUnknown is the state of a session while the listener gives no roster to say whether it runs.
const agentStateUnknown = "unknown"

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
		state = agentStateUnknown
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
	held, err := s.heldOfSessions(ctx, sessionIDs)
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
		row := core.AgentResponse{
			AgentSession: core.AgentSessionOf(session),
			OpenAsks:     openAsks[session.SessionID],
			LastActivity: lastActivity,
		}
		if session.State == envoy.StateLive {
			row.HeldMessages = held[session.SessionID]
		}
		if since, suspended := roster.SuspendedSince(session.SessionID); suspended {
			row.SuspendedSince = new(since.Format(time.RFC3339Nano))
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func (s *Server) withoutHiddenRoles(ctx context.Context, sessions []envoy.Session) ([]envoy.Session, error) {
	viewer, err := s.RequestViewer(ctx)
	if err != nil || access.SeesEveryRow(viewer) {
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
	SessionID    string             `json:"session_id"`
	Title        string             `json:"title"`
	Dir          string             `json:"dir"`
	MachineID    string             `json:"machine_id"`
	Host         string             `json:"host"`
	MachineLabel string             `json:"machine_label,omitempty"`
	Roles        []string           `json:"roles"`
	Capabilities []string           `json:"capabilities"`
	State        string             `json:"state" enum:"live,unresponsive,suspended"`
	FromRecord   bool               `json:"from_record,omitempty"`
	LastSeen     *int64             `json:"last_seen"`
	HeldMessages *core.HeldMessages `json:"held_messages,omitempty"`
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
	roster, err := s.ListingRoster(r.Context(), roster)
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
	matching := func(ctx context.Context) ([]envoy.Session, error) {
		sessions, err := s.withoutHiddenRoles(ctx, roster.Sessions)
		return slices.DeleteFunc(slices.Clone(sessions), func(session envoy.Session) bool {
			_, named := ids[session.SessionID]
			return !named && !slices.ContainsFunc(session.Roles, holdsNamedRole)
		}), err
	}
	matched, err := matching(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	matchedIDs := make([]string, len(matched))
	for index, session := range matched {
		matchedIDs[index] = session.SessionID
	}
	ctx, visibility, err := s.AgentRowsVisibility(r.Context(), w, roster, matchedIDs, nil)
	if err == nil && ctx != r.Context() {
		matched, err = matching(ctx)
	}
	if err == nil {
		matched, err = s.shownRosterRows(ctx, matched, visibility)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	rows := []agentStateRow{}
	for _, session := range matched {
		row := agentStateRow{
			SessionID: session.SessionID, Title: session.Title, Dir: session.Dir, MachineID: session.MachineID,
			Host: cmp.Or(session.Host, session.MachineID), MachineLabel: session.MachineLabel, Roles: session.Roles,
			Capabilities: session.Capabilities, State: session.State, FromRecord: session.FromRecord,
		}
		if session.State != envoy.StateLive {
			row.LastSeen = &session.LastSeen
		}
		rows = append(rows, row)
	}
	slices.SortFunc(rows, func(left, right agentStateRow) int { return strings.Compare(left.SessionID, right.SessionID) })
	page := core.PageOf(rows, query.PageQuery)
	listed := make([]string, len(page.Items))
	for index, row := range page.Items {
		listed[index] = row.SessionID
	}
	held, err := s.heldOfSessions(r.Context(), listed)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	for index, row := range page.Items {
		if row.State == envoy.StateLive {
			page.Items[index].HeldMessages = held[row.SessionID]
		}
	}
	core.WriteJSON(w, http.StatusOK, page)
}

const sessionsHeldStatement = `
	select id, held_count, held_reason from public.agent_sessions
	where id = any($1::text[]) and held_count is not null`

func (s *Server) heldOfSessions(ctx context.Context, ids []string) (map[string]*core.HeldMessages, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	read, err := s.Database().Query(ctx, sessionsHeldStatement, ids)
	if err != nil {
		return nil, fmt.Errorf("read what the listed sessions hold: %w", err)
	}
	byID := map[string]*core.HeldMessages{}
	var id string
	var held core.HeldMessages
	if _, err := pgx.ForEachRow(read, []any{&id, &held.Count, &held.Reason}, func() error {
		byID[id] = &core.HeldMessages{Count: held.Count, Reason: held.Reason}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read what the listed sessions hold: %w", err)
	}
	return byID, nil
}
