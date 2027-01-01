package core

import (
	"context"
	"errors"
	"fmt"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/envoy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/httpanswer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/podview"
	"net/http"
)

type AgentResponse struct {
	envoy.Session
	OpenAsks     int           `json:"open_asks"`
	LastActivity *string       `json:"last_activity"`
	HeldMessages *HeldMessages `json:"held_messages,omitempty"`
}

// HeldMessages is what a session reported it holds because its own message records do not answer
// (PATCH /api/v2/agents/{session_id}): how many, and why. A count of 0 holds nothing and has no
// reason.
type HeldMessages struct {
	Count  int    `json:"count" required:"true" minimum:"0"`
	Reason string `json:"reason,omitempty" closedset:"held_reason,v1"`
}

// SessionHeldText tells the reader of a list of sessions what HeldMessages adds to each row.
const SessionHeldText = "held_messages: {count, reason}, the number of messages the session holds because its own " +
	"message records do not answer, and why, as the session last reported them (PATCH " +
	"/api/v2/agents/{session_id}); left out while it holds none, and while the session is not live."

// AnsweredRoster returns the listener's answer with every session, whoever asks, or answers the request
// with why there is none. Its callers leave out the sessions that the caller of r may not see.
func (s *Server) AnsweredRoster(w http.ResponseWriter, r *http.Request) (RouteRoster, bool) {
	if s.Deps.Envoy == nil {
		WriteError(w, r, apicode.EnvoyUnavailable, "ENVOY_URL is not configured")
		return RouteRoster{}, false
	}

	roster, err := s.sendRouteRoster(r.Context()).whole(r.Context(), s, true)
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

const AgentFromRecordText = "from_record is true on a session that the listener knows by its stored record alone, with " +
	"no registration, and is left out of every other row; such a session takes every delivery mode where its " +
	"capabilities are empty."

type rosterVisibility struct {
	Seen       map[string]bool            `json:"-" dispatch:"private"`
	Bindings   map[string]podview.Binding `json:"-" dispatch:"private"`
	BindingErr error                      `json:"-" dispatch:"private"`
}

func (s *Server) AgentRosterVisibility(ctx context.Context, w http.ResponseWriter, ids []string, withPods bool) (rosterVisibility, error) {
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return rosterVisibility{}, err
	}
	seen, err := s.ProjectVisibleSessions(ctx, s.Database(), ids, viewer)
	if err != nil {
		return rosterVisibility{}, err
	}
	result := rosterVisibility{Seen: seen}
	canOwn := viewer.Person != "" && viewer.Session == "" &&
		(CallerAtOwnSignIn(ctx) || viewer.Restricted && !viewer.AnyPrivate) &&
		!access.SeesEveryRow(viewer) && len(seen) < len(ids)
	answersWithPods := withPods && len(seen) > 0
	if s.Deps.PodView == nil || !canOwn && !answersWithPods {
		return result, nil
	}
	httpanswer.DeclareReadBound(w, PodViewReadBound)
	var timed *AuthTime
	if !answersWithPods {
		timed = AuthTimeOf(ctx)
	}
	stop := timed.Span()
	result.Bindings, result.BindingErr = s.Deps.PodView.Bindings(ctx)
	stop()
	if result.BindingErr != nil {
		if !errors.Is(result.BindingErr, podview.ErrNoLocations) && !accesslog.ClosedByClient(w, result.BindingErr) {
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

// SeesAgent is whether the caller of ctx sees session, by the rule of the list of agents
// (AgentRosterVisibility).
func (s *Server) SeesAgent(ctx context.Context, w http.ResponseWriter, session string) (bool, error) {
	visibility, err := s.AgentRosterVisibility(ctx, w, []string{session}, false)
	return visibility.Seen[session], err
}

// SeesAgentsAfterWait is which of sessions the caller of ctx sees by the same rule, with the caller's projects read again
// (ViewerAfterWait): an answer that a wait held back asks it, since access can end during the wait.
func (s *Server) SeesAgentsAfterWait(ctx context.Context, w http.ResponseWriter, sessions ...string) (map[string]bool, error) {
	ctx, _, err := s.ViewerAfterWait(ctx)
	if err != nil {
		return nil, err
	}
	visibility, err := s.AgentRosterVisibility(ctx, w, sessions, false)
	return visibility.Seen, err
}

const ownedPodSessionsStatement = `select listed.id
	from unnest($1::text[], $2::text[]) as listed (id, pod_owner)
	where not exists (select from session_projects where session_id = listed.id)
		and not exists (select from session_reached_projects where session_id = listed.id)
		and coalesce((select projects->listed.id from route_roster_session_projects where id = true), '[]'::jsonb) = '[]'::jsonb
		and coalesce((select bool_and(login = $3) from session_owners where session_id = listed.id), listed.pod_owner = $3)
		and not (coalesce(($4::jsonb->>'open')::boolean, false) and exists (
			select from agent_sessions used
			where used.id = listed.id and not (($4::jsonb->'sees') ?& (used.target_project_keys || used.project_key))))`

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
	rows, err := s.Deps.Store.Pool.Query(ctx, ownedPodSessionsStatement, candidates, owners, viewer.Person, access.VisibilityArgument(viewer))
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
