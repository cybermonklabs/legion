package core

import (
	"context"
	"errors"
	"fmt"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/podview"
	"net/http"
)

type AgentResponse struct {
	envoy.Session
	OpenAsks     int        `json:"open_asks"`
	LastActivity *string    `json:"last_activity"`
	WorksOn      *AgentWork `json:"works_on,omitempty"`
}

// AgentWorkIssues is the most issues that AgentWork names for one session.
const AgentWorkIssues = 5

// AgentWork is the work of one session that GET /api/v2/agents adds with include=works_on: the
// keys of the open issues the caller may read whose claim the session holds or whose route reaches
// it, in key order, at most AgentWorkIssues of them, and More when there are more.
type AgentWork struct {
	Issues []string `json:"issues"`
	More   bool     `json:"more"`
}

func (s *Server) RosterSessions(w http.ResponseWriter, r *http.Request) ([]envoy.Session, bool) {
	roster, ok := s.Roster(w, r)
	return roster.Sessions, ok
}

// Roster is the listener's answered list of sessions with the role holders it gives, or false after
// it wrote the answer that the listener is not configured, refills or has not answered.
func (s *Server) Roster(w http.ResponseWriter, r *http.Request) (RouteRoster, bool) {
	if s.Deps.Envoy == nil {
		WriteError(w, r, apicode.EnvoyUnavailable, "ENVOY_URL is not configured")
		return RouteRoster{}, false
	}

	roster, err := s.ReadRouteRoster(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return RouteRoster{}, false
	}
	if !roster.Answered && s.Lifetime.Err() != nil {
		roster = s.ListRouteRoster(r.Context())
	}
	if !roster.Answered {
		if roster.Reason == model.RouteReasonRefilling {
			WriteEnvoyRefilling(w, r, roster.RetryAfter)
			return RouteRoster{}, false
		}
		s.WriteEnvoyError(w, r, roster.Err)
		return RouteRoster{}, false
	}
	return roster, true
}

const AgentRosterScope = "Project-based visibility fails closed while private projects exist and the session-project " +
	"backfill is unfinished. A signed-in person can still see their own session when a fresh, trusted pod binding " +
	"matches it and there is no project evidence for the session. A stored session owner takes precedence over " +
	"the owner attested by the pod."

type rosterVisibility struct {
	Seen       map[string]bool            `json:"-" dispatch:"private"`
	Bindings   map[string]podview.Binding `json:"-" dispatch:"private"`
	BindingErr error                      `json:"-" dispatch:"private"`
}

func (s *Server) AgentRosterVisibility(ctx context.Context, ids []string, withPods bool) (rosterVisibility, error) {
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return rosterVisibility{}, err
	}
	seen, err := s.projectVisibleSessions(ctx, ids, viewer)
	if err != nil {
		return rosterVisibility{}, err
	}
	result := rosterVisibility{Seen: seen}
	canOwn := viewer.Person != "" && viewer.Session == "" && !access.SeesEveryRow(viewer) && len(seen) < len(ids)
	answersWithPods := withPods && len(seen) > 0
	if s.Deps.PodView == nil || !canOwn && !answersWithPods {
		return result, nil
	}
	var timed *AuthTime
	if !answersWithPods {
		timed = AuthTimeOf(ctx)
	}
	stop := timed.Span()
	result.Bindings, result.BindingErr = s.Deps.PodView.Bindings(ctx)
	stop()
	if result.BindingErr != nil {
		if !errors.Is(result.BindingErr, podview.ErrNoLocations) {
			s.Log().WarnContext(ctx, "dispatch: cannot read the recorded pod bindings",
				append([]any{"operation", RouteName(ctx)}, apirefusal.LogFields(result.BindingErr)...)...)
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

func (s *Server) projectVisibleSessions(ctx context.Context, ids []string, viewer model.Viewer) (map[string]bool, error) {
	seen := make(map[string]bool, len(ids))
	if access.SeesEveryRow(viewer) || len(ids) == 0 {
		for _, id := range ids {
			seen[id] = true
		}
		return seen, nil
	}
	defer AuthTimeOf(ctx).Span()()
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

const ownedPodSessionsStatement = `select listed.id
	from unnest($1::text[], $2::text[]) as listed (id, pod_owner)
	where not exists (select from session_projects where session_id = listed.id)
		and not exists (select from session_reached_projects where session_id = listed.id)
		and coalesce((select projects->listed.id from route_roster_session_projects where id = true), '[]'::jsonb) = '[]'::jsonb
		and coalesce((select bool_and(login = $3) from session_owners where session_id = listed.id), listed.pod_owner = $3)`

func (s *Server) addOwnedPodSessions(ctx context.Context, viewer model.Viewer, ids []string, visibility rosterVisibility) error {
	defer AuthTimeOf(ctx).Span()()
	var candidates, owners []string
	for _, id := range ids {
		if binding, ok := visibility.Bindings[id]; ok && !visibility.Seen[id] {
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
		visibility.Seen[id] = true
	}
	return rows.Err()
}

type AgentStatesQuery struct {
	PageQuery `dispatch:"private"`
	ID        []string `query:"id"`
	Role      []string `query:"role"`
}

func CheckAgentStatesQuery(query AgentStatesQuery) error {
	switch named := len(query.ID) + len(query.Role); {
	case named == 0:
		return Errorf(apicode.InvalidQuery,
			"id or role is required: name each session a page draws in an id parameter of its own and each role in a "+
				"role parameter of its own, 1 to %d values in all", contracts.KnownSessionsMax)
	case named > contracts.KnownSessionsMax:
		return Errorf(apicode.InvalidQuery,
			"id and role name at most %d values in all (%d named)", contracts.KnownSessionsMax, named)
	}
	for _, parameter := range []struct {
		key    string
		values []string
	}{{"id", query.ID}, {"role", query.Role}} {
		for _, value := range parameter.values {
			switch {
			case value == "":
				return Errorf(apicode.InvalidQuery, "%s holds an empty value", parameter.key)
			case len(value) > KnownSessionIDMax:
				return Errorf(apicode.InvalidQuery,
					"%s names a value of %d bytes, and no reference in text names one longer than %d",
					parameter.key, len(value), KnownSessionIDMax)
			}
		}
	}
	return nil
}
