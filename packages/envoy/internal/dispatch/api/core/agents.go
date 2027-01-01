package core

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/podview"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	roster, err := s.AskedRoster(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return RouteRoster{}, false
	}
	if !roster.Answered {
		s.WriteUnansweredRoster(w, r, roster)
		return RouteRoster{}, false
	}
	return roster, true
}

// AskedRoster returns the listener's answer with every session, whoever asks. A roster that is not
// Answered lists none, and its Reason or Err says why, except where no listener is configured.
func (s *Server) AskedRoster(ctx context.Context) (RouteRoster, error) {
	if s.Deps.Envoy == nil {
		return RouteRoster{}, nil
	}
	roster, err := s.sendRouteRoster(ctx).whole(ctx, s, true)
	if err == nil && !roster.Answered && s.Lifetime.Err() != nil {
		roster = s.ListRouteRoster(ctx)
	}
	return roster, err
}

func (s *Server) WriteUnansweredRoster(w http.ResponseWriter, r *http.Request, roster RouteRoster) {
	switch {
	case s.Deps.Envoy == nil:
		WriteError(w, r, apicode.EnvoyUnavailable, "ENVOY_URL is not configured")
	case roster.Reason == model.RouteReasonRefilling:
		WriteEnvoyRefilling(w, r, roster.RetryAfter)
	default:
		s.WriteEnvoyError(w, r, roster.Err)
	}
}

const AgentRosterScope = "Project-based visibility fails closed while private projects exist and the session-project " +
	"backfill is unfinished. A signed-in person can still see their own session when a fresh, trusted pod binding " +
	"matches it and there is no project evidence for the session. A stored session owner takes precedence over " +
	"the owner attested by the pod."

const AgentFromRecordText = "from_record is true on a session that the listener knows by its stored record alone, with " +
	"no registration, and is left out of every other row; such a session takes every delivery mode where its " +
	"capabilities are empty."

type RosterVisibility struct {
	Seen       map[string]bool            `json:"-" dispatch:"private"`
	Bindings   map[string]podview.Binding `json:"-" dispatch:"private"`
	BindingErr error                      `json:"-" dispatch:"private"`
}

// AgentRosterVisibility says which of ids the caller of ctx sees, and brings the pod bindings where that
// needs them or the caller sees one of podsOf, the sessions whose pods the answer brings.
func (s *Server) AgentRosterVisibility(ctx context.Context, w http.ResponseWriter, ids, podsOf []string) (RosterVisibility, error) {
	result, viewer, canOwn, err := s.projectRosterVisibility(ctx, ids)
	if err != nil {
		return RosterVisibility{}, err
	}
	answersWithPods := slices.ContainsFunc(podsOf, func(id string) bool { return result.Seen[id] })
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
			return RosterVisibility{}, err
		}
	}
	return result, nil
}

// RosterVisibilityAfterWait says again which of ids the caller sees, by their projects as ctx carries
// them now (ViewerAfterWait) and by the pod bindings of before, which it does not wait for again.
func (s *Server) RosterVisibilityAfterWait(ctx context.Context, ids []string, before RosterVisibility) (RosterVisibility, error) {
	result, viewer, canOwn, err := s.projectRosterVisibility(ctx, ids)
	if err != nil {
		return RosterVisibility{}, err
	}
	result.Bindings, result.BindingErr = before.Bindings, before.BindingErr
	if canOwn {
		err = s.addOwnedPodSessions(ctx, viewer, ids, result)
	}
	return result, err
}

// projectRosterVisibility says which of ids the caller of ctx sees by their projects, and whether
// a pod can show them another as their own.
func (s *Server) projectRosterVisibility(ctx context.Context, ids []string) (result RosterVisibility, viewer model.Viewer, canOwn bool, err error) {
	if viewer, err = s.RequestViewer(ctx); err != nil {
		return result, viewer, false, err
	}
	if result.Seen, err = s.ProjectVisibleSessions(ctx, s.Database(), ids, viewer); err != nil {
		return result, viewer, false, err
	}
	canOwn = viewer.Person != "" && viewer.Session == "" &&
		(CallerAtOwnSignIn(ctx) || viewer.Restricted && !viewer.AnyPrivate) &&
		!access.SeesEveryRow(viewer) && len(result.Seen) < len(ids)
	return result, viewer, canOwn, nil
}

// SeesAgent is whether the caller of ctx sees session, by the rule of the list of agents
// (AgentRosterVisibility).
func (s *Server) SeesAgent(ctx context.Context, w http.ResponseWriter, session string) (bool, error) {
	visibility, err := s.AgentRosterVisibility(ctx, w, []string{session}, nil)
	return visibility.Seen[session], err
}

var addressedSessionStatement = `select ` + access.AddressedSessionClause("$1::text", "$2")

// MayWriteToAgent is whether the caller of ctx may write to session: a full member to an agent that they see, and a limited
// member to an agent whose answers they then read (access.AddressedSessionClause).
func (s *Server) MayWriteToAgent(ctx context.Context, w http.ResponseWriter, session string) (bool, error) {
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return false, err
	}
	if viewer.Open {
		return s.SeesAgent(ctx, w, session)
	}
	var may bool
	if err := s.Database().QueryRow(ctx, addressedSessionStatement, session, access.VisibilityArgument(viewer)).Scan(&may); err != nil {
		return false, fmt.Errorf("read whether a limited member may write to session %q: %w", session, err)
	}
	return may, nil
}

// SeesAgentsAfterWait is which of sessions the caller of ctx sees by the same rule, with the caller's projects read again
// (ViewerAfterWait): an answer that a wait held back asks it, since access can end during the wait.
func (s *Server) SeesAgentsAfterWait(ctx context.Context, w http.ResponseWriter, sessions ...string) (map[string]bool, error) {
	ctx, _, err := s.ViewerAfterWait(ctx)
	if err != nil {
		return nil, err
	}
	visibility, err := s.AgentRosterVisibility(ctx, w, sessions, nil)
	return visibility.Seen, err
}

const ownedPodSessionsStatement = `select listed.id
	from unnest($1::text[], $2::text[]) as listed (id, pod_owner)
	where not exists (select from session_projects where session_id = listed.id)
		and not exists (select from session_reached_projects where session_id = listed.id)
		and coalesce((select bool_and(login = $3) from session_owners where session_id = listed.id), listed.pod_owner = $3)
		and not (coalesce(($4::jsonb->>'open')::boolean, false) and exists (
			select from agent_sessions used
			where used.id = listed.id and not (($4::jsonb->'sees') ?& (used.target_project_keys || used.project_key))))`

func (s *Server) addOwnedPodSessions(ctx context.Context, viewer model.Viewer, ids []string, visibility RosterVisibility) error {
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
	if err := store.AsOwnerIn(ctx, s.Deps.Store.Pool, store.OwnerReadsAccess, func(q store.Queryer) error {
		rows, err := q.Query(ctx, ownedPodSessionsStatement, candidates, owners, viewer.Person, access.VisibilityArgument(viewer))
		if err != nil {
			return err
		}
		var id string
		_, err = pgx.ForEachRow(rows, []any{&id}, func() error {
			visibility.Seen[id] = true
			return nil
		})
		return err
	}); err != nil {
		return fmt.Errorf("query the caller's unprojected pod sessions: %w", err)
	}
	return nil
}

type AgentStatesQuery struct {
	PageQuery `dispatch:"private"`
	ID        []string `query:"id"`
	Role      []string `query:"role"`
}

func CheckAgentStatesQuery(query AgentStatesQuery) error {
	if len(query.ID)+len(query.Role) == 0 {
		return Errorf(apicode.InvalidQuery,
			"id or role is required: name each session a page draws in an id parameter of its own and each role in a "+
				"role parameter of its own, 1 to %d values in all", contracts.KnownSessionsMax)
	}
	return CheckNamedAgents("id", query.ID, query.Role, apicode.InvalidQuery, apicode.InvalidQuery)
}

func CheckNamedAgents(idKey string, ids, roles []string, invalid, pastBound apicode.Code) error {
	if named := len(ids) + len(roles); named > contracts.KnownSessionsMax {
		return Errorf(pastBound,
			"%s and role name at most %d values in all (%d named)", idKey, contracts.KnownSessionsMax, named)
	}
	for _, parameter := range []struct {
		key    string
		values []string
	}{{idKey, ids}, {"role", roles}} {
		for _, value := range parameter.values {
			switch {
			case value == "":
				return Errorf(invalid, "%s holds an empty value", parameter.key)
			case len(value) > KnownSessionIDMax:
				return Errorf(pastBound,
					"%s names a value of %d bytes, and no reference in text names one longer than %d",
					parameter.key, len(value), KnownSessionIDMax)
			}
		}
	}
	return nil
}
