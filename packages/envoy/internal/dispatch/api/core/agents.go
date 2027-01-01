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

// AnsweredRoster returns the listener's answer with every session, whoever asks, and the request to go on with
// (AskedRoster), or answers the request with why there is none. Its callers leave out the sessions that the caller of the
// request may not see.
func (s *Server) AnsweredRoster(w http.ResponseWriter, r *http.Request) (*http.Request, RouteRoster, bool) {
	ctx, roster, err := s.AskedRoster(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return r, RouteRoster{}, false
	}
	if !roster.Answered {
		s.WriteUnansweredRoster(w, r, roster)
		return r, RouteRoster{}, false
	}
	return r.WithContext(ctx), roster, true
}

// AskedRoster returns the listener's answer with every session, whoever asks, and the context to go on with, which
// CallerAfterWait answers where the roster Waited. A roster that is not Answered lists none, and its Reason or Err says why,
// except where no listener is configured.
func (s *Server) AskedRoster(ctx context.Context) (context.Context, RouteRoster, error) {
	if s.Deps.Envoy == nil {
		return ctx, RouteRoster{}, nil
	}
	roster, err := s.sendRouteRoster(ctx).whole(ctx, s, true)
	if err == nil && !roster.Answered && s.Lifetime.Err() != nil {
		roster = s.ListRouteRoster(ctx)
	}
	if err == nil && roster.Waited {
		ctx, err = s.CallerAfterWait(ctx)
	}
	return ctx, roster, err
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
	Seen         map[string]bool            `json:"-" dispatch:"private"`
	Bindings     map[string]podview.Binding `json:"-" dispatch:"private"`
	BindingErr   error                      `json:"-" dispatch:"private"`
	bindingsRead bool
}

// AgentRosterVisibility says which of ids the caller of ctx sees. It asks for the pod bindings where a pod can show
// one more of them to be the caller's own, or the caller sees one of podsOf, the sessions whose pods the answer brings.
// Where that took a wait it decides again, and the context that it returns carries the caller's projects as they stand then, for
// all that the answer reads next.
func (s *Server) AgentRosterVisibility(ctx context.Context, w http.ResponseWriter, ids, podsOf []string) (context.Context, RosterVisibility, error) {
	result, podCanAdd, err := s.decideRoster(ctx, ids, RosterVisibility{})
	if err != nil {
		return ctx, result, err
	}
	answersWithPods := s.Deps.PodView != nil && slices.ContainsFunc(podsOf, func(id string) bool { return result.Seen[id] })
	if len(podCanAdd) == 0 && !answersWithPods {
		return ctx, result, nil
	}
	var timed *AuthTime
	if !answersWithPods {
		timed = AuthTimeOf(ctx)
	}
	stop := timed.Span()
	waited := s.ReadPodBindings(ctx, w, &result)
	stop()
	if waited {
		if ctx, err = s.CallerAfterWait(ctx); err == nil {
			result, err = s.RosterVisibilityAfterWait(ctx, ids, result)
		}
		return ctx, result, err
	}
	return ctx, result, s.addOwnPodSessions(ctx, podCanAdd, result)
}

// ReadPodBindings brings the pod bindings into visibility, where it does not hold them yet, and says whether that took a
// wait. An answer from the server's memory is none.
func (s *Server) ReadPodBindings(ctx context.Context, w http.ResponseWriter, visibility *RosterVisibility) (waited bool) {
	if visibility.bindingsRead {
		return false
	}
	visibility.bindingsRead = true
	if stored, ok := s.Deps.PodView.StoredBindings(); ok {
		visibility.Bindings = stored
		return false
	}
	httpanswer.DeclareReadBound(w, PodViewReadBound)
	visibility.Bindings, visibility.BindingErr = s.Deps.PodView.Bindings(ctx)
	if err := visibility.BindingErr; err != nil && !errors.Is(err, podview.ErrNoLocations) && !accesslog.ClosedByClient(w, err) {
		s.Log().WarnContext(ctx, "dispatch: cannot read the recorded pod bindings",
			append([]any{"operation", RouteName(ctx)}, apirefusal.LogFields(err)...)...)
	}
	return true
}

// RosterVisibilityAfterWait says again which of ids the caller sees, by their projects as ctx carries
// them now and by the pod bindings of before, which it does not wait for again.
func (s *Server) RosterVisibilityAfterWait(ctx context.Context, ids []string, before RosterVisibility) (RosterVisibility, error) {
	result, _, err := s.decideRoster(ctx, ids, before)
	return result, err
}

// decideRoster says which of ids the caller of ctx sees, by their projects and by the bindings of before. Without
// bindings, podCanAdd holds those of ids that a pod could show to be the caller's own.
func (s *Server) decideRoster(ctx context.Context, ids []string, before RosterVisibility) (result RosterVisibility, podCanAdd []string, err error) {
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return RosterVisibility{}, nil, err
	}
	result = before
	if result.Seen, err = s.ProjectVisibleSessions(ctx, s.Database(), ids, viewer); err != nil {
		return RosterVisibility{}, nil, err
	}
	if s.Deps.PodView == nil || viewer.Person == "" || viewer.Session != "" ||
		!CallerAtOwnSignIn(ctx) && (!viewer.Restricted || viewer.AnyPrivate) ||
		access.SeesEveryRow(viewer) || len(result.Seen) == len(ids) {
		return result, nil, nil
	}
	if before.bindingsRead {
		return result, nil, s.addOwnPodSessions(ctx, ids, result)
	}
	podCanAdd, err = s.ownPodSessions(ctx, ids, result)
	return result, podCanAdd, err
}

// addOwnPodSessions adds to visibility those of ids that its bindings show to be the caller's own.
func (s *Server) addOwnPodSessions(ctx context.Context, ids []string, visibility RosterVisibility) error {
	own, err := s.ownPodSessions(ctx, ids, visibility)
	for _, id := range own {
		visibility.Seen[id] = true
	}
	return err
}

// SeesAgent is whether the caller of ctx sees session, by the rule of the list of agents, and the context to go on
// with (AgentRosterVisibility).
func (s *Server) SeesAgent(ctx context.Context, w http.ResponseWriter, session string) (context.Context, bool, error) {
	ctx, visibility, err := s.AgentRosterVisibility(ctx, w, []string{session}, nil)
	return ctx, visibility.Seen[session], err
}

// SeesAgentsAfterWait is which of sessions the caller of ctx sees by the same rule, with the caller's projects read again
// since a wait, and the context that carries them.
func (s *Server) SeesAgentsAfterWait(ctx context.Context, w http.ResponseWriter, sessions ...string) (context.Context, map[string]bool, error) {
	ctx, err := s.CallerAfterWait(ctx)
	if err != nil {
		return ctx, nil, err
	}
	ctx, visibility, err := s.AgentRosterVisibility(ctx, w, sessions, nil)
	return ctx, visibility.Seen, err
}

// A pod_owner of null stands for bindings that are not read yet, and rules no session out.
const ownedPodSessionsStatement = `select listed.id
	from unnest($1::text[], $2::text[]) as listed (id, pod_owner)
	where not exists (select from session_projects where session_id = listed.id)
		and not exists (select from session_reached_projects where session_id = listed.id)
		and coalesce((select bool_and(login = $3) from session_owners where session_id = listed.id), listed.pod_owner = $3, true)
		and not (coalesce(($4::jsonb->>'open')::boolean, false) and exists (
			select from agent_sessions used
			where used.id = listed.id and not (($4::jsonb->'sees') ?& (used.target_project_keys || used.project_key))))`

// ownPodSessions answers the sessions of ids that their projects do not show to the caller and their pod's owner does.
// Without bindings it answers each that a pod's owner could show.
func (s *Server) ownPodSessions(ctx context.Context, ids []string, visibility RosterVisibility) ([]string, error) {
	defer AuthTimeOf(ctx).Span()()
	var candidates []string
	var owners []*string
	for _, id := range ids {
		binding, bound := visibility.Bindings[id]
		if visibility.Seen[id] || visibility.bindingsRead && !bound {
			continue
		}
		candidates = append(candidates, id)
		if bound {
			owners = append(owners, &binding.Owner)
		} else {
			owners = append(owners, nil)
		}
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return nil, err
	}
	var own []string
	if err := store.AsOwnerIn(ctx, s.Deps.Store.Pool, store.OwnerReadsAccess, func(q store.Queryer) error {
		rows, err := q.Query(ctx, ownedPodSessionsStatement, candidates, owners, viewer.Person, access.VisibilityArgument(viewer))
		if err != nil {
			return err
		}
		own, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	}); err != nil {
		return nil, fmt.Errorf("query the caller's unprojected pod sessions: %w", err)
	}
	return own, nil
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
