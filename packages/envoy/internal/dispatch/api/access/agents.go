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
	"github.com/sjawhar/envoy/internal/dispatch/store"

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
	counts := make(map[string]int)
	if err := store.AsOwnerIn(ctx, s.StoreOf(ctx).Pool, store.OwnerTalliesSeenAgents, func(q store.Queryer) error {
		rows, err := q.Query(ctx, agentOpenAsksQuery, sessionIDs, credential)
		if err != nil {
			return err
		}
		var sessionID string
		var count int
		_, err = pgx.ForEachRow(rows, []any{&sessionID, &count}, func() error {
			counts[sessionID] = count
			return nil
		})
		return err
	}); err != nil {
		return nil, fmt.Errorf("count the open asks of agents: %w", err)
	}
	return counts, nil
}

var agentLastActivityQuery = agentLastActivitySQL(``)

func agentLastActivitySQL(sight string) string {
	return `
		select s.id, newest.created_at
		from unnest($1::text[]) s(id)
		cross join lateral (
			select e.created_at
			from events e
			where e.actor->>'kind' = 'session' and e.actor->>'id' = s.id and e.type <> 'check_in.reminded'` + sight + `
			order by e.created_at desc
			limit 1
		) newest
	`
}

var eventNamesAgentSQL = `(e.actor->>'id' = ` + liveEventReaderSQL + `::jsonb->>'session' or ` + access.WorkflowWriterClause(`e.actor`, liveEventReaderSQL) + `)`

func seenAgentLastActivityQuery(ctx context.Context, caller model.Actor, sessionIDs []string) (string, []any, error) {
	prefix, sight, arguments, err := eventLogRecordVisibility(ctx, caller, []any{sessionIDs})
	return prefix + agentLastActivitySQL(sight+` and `+eventNamesAgentSQL), arguments, err
}

func (s *Server) agentLastActivity(ctx context.Context, sessionIDs []string) (map[string]time.Time, error) {
	query, arguments := agentLastActivityQuery, []any{sessionIDs}
	if core.ViewerHidesRows(ctx) {
		caller, _, admitted := core.AdmittedCallerIn(ctx)
		if !admitted {
			return nil, core.ErrNoAdmittedCaller
		}
		var err error
		if query, arguments, err = seenAgentLastActivityQuery(ctx, caller, sessionIDs); err != nil {
			return nil, err
		}
	}
	activity := make(map[string]time.Time)
	if err := store.AsOwnerIn(ctx, s.StoreOf(ctx).Pool, store.OwnerTalliesSeenAgents, func(q store.Queryer) error {
		rows, err := q.Query(ctx, query, arguments...)
		if err != nil {
			return err
		}
		var sessionID string
		var createdAt time.Time
		_, err = pgx.ForEachRow(rows, []any{&sessionID, &createdAt}, func() error {
			activity[sessionID] = createdAt
			return nil
		})
		return err
	}); err != nil {
		return nil, fmt.Errorf("read the last activity of agents: %w", err)
	}
	return activity, nil
}

const limitedMembersAgentsText = "A limited member gets only the agents that signed in for them."

var newestHeartbeatFirst = core.QuerySort{Field: "last_seen", Descending: true}

func (s *Server) listAgents(w http.ResponseWriter, r *http.Request) {
	roster, ok := s.AnsweredRoster(w, r)
	if !ok {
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

// SeenAgents answers the sessions of roster that the caller of ctx sees, and the context to read their rows with.
func (s *Server) SeenAgents(ctx context.Context, w http.ResponseWriter, roster core.RouteRoster, order core.QuerySort) (context.Context, []string, error) {
	sessionIDs := roster.SessionIDsIn(order)
	if len(sessionIDs) == 0 {
		return ctx, nil, nil
	}
	ctx, visibility, err := s.AgentRosterVisibility(ctx, w, sessionIDs, nil)
	if err != nil {
		return ctx, nil, err
	}
	return ctx, slices.DeleteFunc(sessionIDs, func(sessionID string) bool { return !visibility.Seen[sessionID] }), nil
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
	titles, err := s.SeenSessionTitles(ctx, s.StoreOf(ctx).Pool, slices.DeleteFunc(slices.Clone(ids), roster.Lists))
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
			Session:      session,
			OpenAsks:     openAsks[session.SessionID],
			LastActivity: lastActivity,
		}
		if session.State == envoy.StateLive {
			row.HeldMessages = held[session.SessionID]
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
	var hidden []string
	if err := store.AsOwnerIn(ctx, s.StoreOf(ctx).Pool, store.OwnerReadsAccess, func(q store.Queryer) error {
		rows, err := q.Query(ctx, `select named.key from unnest($1::text[]) named(key) where not `+
			access.RoleProjectClause("named.key", "$2"), projects, access.VisibilityArgument(viewer))
		if err != nil {
			return err
		}
		hidden, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	}); err != nil {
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
	State        string             `json:"state" enum:"live,unresponsive"`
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
	ctx, visibility, err := s.AgentRosterVisibility(r.Context(), w, matchedIDs, nil)
	if err == nil && ctx != r.Context() {
		matched, err = matching(ctx)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	rows := []agentStateRow{}
	for _, session := range matched {
		if !visibility.Seen[session.SessionID] {
			continue
		}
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
	byID := map[string]*core.HeldMessages{}
	if err := store.AsOwnerIn(ctx, s.StoreOf(ctx).Pool, store.OwnerTalliesSeenAgents, func(q store.Queryer) error {
		rows, err := q.Query(ctx, sessionsHeldStatement, ids)
		if err != nil {
			return err
		}
		var id string
		var held core.HeldMessages
		_, err = pgx.ForEachRow(rows, []any{&id, &held.Count, &held.Reason}, func() error {
			byID[id] = &core.HeldMessages{Count: held.Count, Reason: held.Reason}
			return nil
		})
		return err
	}); err != nil {
		return nil, fmt.Errorf("read what the listed sessions hold: %w", err)
	}
	return byID, nil
}
