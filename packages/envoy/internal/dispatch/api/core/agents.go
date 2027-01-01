package core

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/podview"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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
