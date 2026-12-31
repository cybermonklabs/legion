package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

// AgentSight is what one caller may be told of the agents that an answer names. Its zero value hides
// every agent, and each value hides an agent that it was not asked about.
type AgentSight struct {
	everyone bool
	viewer   model.Viewer
	reads    map[string]bool
	unplaced map[string]bool
}

// Hides reports whether the caller may not be told of session at all.
func (sight AgentSight) Hides(session string) bool {
	_, seen := sight.reads[session]
	return !sight.everyone && !seen
}

// HidesConversation reports whether the caller may not read the conversation of session, which its
// title, the place where it runs and its own reports belong to.
func (sight AgentSight) HidesConversation(session string) bool {
	return !sight.everyone && !sight.reads[session]
}

// HidesActor reports whether the caller may not be told of actor, whose own project and owner count
// beside what is stored of its session.
func (sight AgentSight) HidesActor(actor model.Actor) bool {
	if sight.everyone || actor.Kind != "session" {
		return false
	}
	if hidesDispatchActor(actor, "", sight.viewer.Reads) {
		return true
	}
	owner := Deref(actor.Owner)
	actsForViewer := owner != "" && model.CanonicalLogin(owner) == sight.viewer.Person
	return sight.Hides(actor.ID) && !(actsForViewer && sight.unplaced[actor.ID])
}

func (sight AgentSight) hidesProject(project string) bool {
	return !sight.everyone && !sight.viewer.Reads(project)
}

func (sight AgentSight) digest() string {
	hash := sha256.New()
	for _, session := range slices.Sorted(maps.Keys(sight.reads)) {
		_, _ = fmt.Fprintf(hash, "%q %t\n", session, sight.reads[session])
	}
	return hex.EncodeToString(hash.Sum(nil))
}

var toldSessionsQuery = `select told.id from (` + access.RosterSessionsSQL + `) told
	where told.id = $2::jsonb->>'session' or not exists (select from public.agent_sessions stored
		where stored.id = told.id and stored.project_key is not null and not ` + access.ProjectClause("stored.project_key", "$2") + `)`

var agentSightQuery = `select asked.id, seen.id is not null,
		seen.id is not null and coalesce(` + access.SessionContentClause("seen.id", "$2") + `, false),
		not exists (select from public.session_projects placed where placed.session_id = asked.id)
			and not exists (select from public.agent_sessions own where own.id = asked.id and own.project_key is not null)
			and coalesce((select projects -> asked.id from public.route_roster_session_projects where id), '[]') = '[]'
	from unnest($1::text[]) asked(id) left join (` + toldSessionsQuery + `) seen on seen.id = asked.id`

// ReadAgentSight reads what viewer may be told of each agent of sessions, with one statement for all
// of them and with none for a viewer who sees every row.
func ReadAgentSight(ctx context.Context, q Queryer, viewer model.Viewer, sessions []string) (AgentSight, error) {
	if access.SeesEveryRow(viewer) {
		return AgentSight{everyone: true}, nil
	}
	if len(sessions) == 0 {
		return AgentSight{}, nil
	}
	defer AuthTimeOf(ctx).Span()()
	rows, err := q.Query(ctx, agentSightQuery, sessions, access.VisibilityArgument(viewer))
	if err != nil {
		return AgentSight{}, fmt.Errorf("read what the caller may be told of agents: %w", err)
	}
	sight := AgentSight{viewer: viewer, reads: make(map[string]bool, len(sessions)), unplaced: map[string]bool{}}
	var session string
	var seen, reads, unplaced bool
	if _, err := pgx.ForEachRow(rows, []any{&session, &seen, &reads, &unplaced}, func() error {
		if seen {
			sight.reads[session] = reads
		}
		sight.unplaced[session] = unplaced
		return nil
	}); err != nil {
		return AgentSight{}, fmt.Errorf("read what the caller may be told of agents: %w", err)
	}
	return sight, nil
}

// VisibleSessions reads which of sessions viewer may be told of.
func VisibleSessions(ctx context.Context, q Queryer, viewer model.Viewer, sessions []string) (map[string]bool, error) {
	seen := make(map[string]bool, len(sessions))
	if access.SeesEveryRow(viewer) || len(sessions) == 0 {
		for _, session := range sessions {
			seen[session] = true
		}
		return seen, nil
	}
	defer AuthTimeOf(ctx).Span()()
	rows, err := q.Query(ctx, toldSessionsQuery, sessions, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, fmt.Errorf("query the sessions the caller sees: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the sessions the caller sees: %w", err)
	}
	for _, id := range ids {
		seen[id] = true
	}
	return seen, nil
}

var hiddenRoleProjectsQuery = `select named.key from unnest($1::text[]) named(key) where not ` +
	access.RoleProjectClause("named.key", "$2")

// HiddenRoles reads which of roles name a project whose roles viewer may not be told of.
func HiddenRoles(ctx context.Context, q Queryer, viewer model.Viewer, roles []string) (map[string]bool, error) {
	if viewer.All || !viewer.AnyPrivate {
		return nil, nil
	}
	var projects []string
	for _, role := range roles {
		for _, project := range legionclaim.RoleProjects(role) {
			if !slices.Contains(projects, project) {
				projects = append(projects, project)
			}
		}
	}
	if len(projects) == 0 {
		return nil, nil
	}
	defer AuthTimeOf(ctx).Span()()
	rows, err := q.Query(ctx, hiddenRoleProjectsQuery, projects, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, fmt.Errorf("read which roles name a hidden project: %w", err)
	}
	hidden, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which roles name a hidden project: %w", err)
	}
	hiddenRoles := map[string]bool{}
	for _, role := range roles {
		if slices.ContainsFunc(legionclaim.RoleProjects(role), func(project string) bool { return slices.Contains(hidden, project) }) {
			hiddenRoles[role] = true
		}
	}
	return hiddenRoles, nil
}
