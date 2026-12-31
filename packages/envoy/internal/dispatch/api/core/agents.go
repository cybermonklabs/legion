package core

import (
	"context"
	"errors"
	"fmt"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/podview"
	"net/http"
	"time"
)

type AgentResponse struct {
	envoy.Session
	OpenAsks     int     `json:"open_asks"`
	LastActivity *string `json:"last_activity"`
}

func (s *Server) AgentsRoster(w http.ResponseWriter, r *http.Request, keep bool) (RouteRoster, bool) {
	if s.Deps.Envoy == nil {
		WriteError(w, r, apicode.EnvoyUnavailable, "ENVOY_URL is not configured")
		return RouteRoster{}, false
	}

	ownFetch := func() (RouteRoster, error) {
		if keep {
			return s.FetchAndStoreRouteRoster(r.Context())
		}
		return s.ListRouteRoster(r.Context()), nil
	}
	var roster RouteRoster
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
		return RouteRoster{}, false
	}
	if !roster.Answered {
		if roster.Reason == model.RouteReasonRefilling {
			WriteEnvoyRefilling(w, r, roster.RetryAfter)
			return RouteRoster{}, false
		}
		s.WriteEnvoyError(w, r, roster.Err)
		return RouteRoster{}, false
	}
	if roster.Listing == nil {
		roster.Listing = &AgentsListing{}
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
			s.Log().WarnContext(ctx, "dispatch: cannot read the recorded pod bindings", "error", result.BindingErr)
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

var ownedPodSessionsStatement = OwnedPodSessionsSelect("$1", "$2", "$3")

func OwnedPodSessionsSelect(ids, owners, person string) string {
	return `select listed.id
	from unnest(` + ids + `::text[], ` + owners + `::text[]) as listed (id, pod_owner)
	where not exists (select from session_projects where session_id = listed.id)
		and not exists (select from session_reached_projects where session_id = listed.id)
		and coalesce(((select projects || '{}'::jsonb from route_roster_session_projects where id = true)->listed.id), '[]'::jsonb) = '[]'::jsonb
		and coalesce((select bool_and(login = ` + person + `) from session_owners where session_id = listed.id), listed.pod_owner = ` + person + `)`
}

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
