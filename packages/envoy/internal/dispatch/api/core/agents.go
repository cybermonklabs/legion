package core

import (
	"context"
	"errors"
	"fmt"
	"net/http"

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

type RosterVisibility struct {
	Seen         map[string]bool            `json:"-" dispatch:"private"`
	Bindings     map[string]podview.Binding `json:"-" dispatch:"private"`
	BindingErr   error                      `json:"-" dispatch:"private"`
	bindingsRead bool
}

// AgentRosterVisibility says which of ids the caller of ctx sees. It decides by the pod bindings that the reader has in
// memory. Where that has none, it asks for them where a pod can show one more of ids to be the caller's own, or the caller sees
// one of them and the answer brings their pods (withPods). After that wait it decides again, and the context that it returns
// carries the caller's projects as they stand then, for all that the answer reads next.
func (s *Server) AgentRosterVisibility(ctx context.Context, w http.ResponseWriter, ids []string, withPods bool) (context.Context, RosterVisibility, error) {
	var stored RosterVisibility
	if s.Deps.PodView != nil {
		stored.Bindings, stored.bindingsRead = s.Deps.PodView.StoredBindings()
	}
	result, podCanAdd, err := s.decideRoster(ctx, ids, stored)
	if err != nil || stored.bindingsRead {
		return ctx, result, err
	}
	answersWithPods := withPods && s.Deps.PodView != nil && len(result.Seen) > 0
	if !podCanAdd && !answersWithPods {
		return ctx, result, nil
	}
	var timed *AuthTime
	if !answersWithPods {
		timed = AuthTimeOf(ctx)
	}
	stop := timed.Span()
	s.readPodBindings(ctx, w, &result)
	stop()
	if ctx, err = s.CallerAfterWait(ctx); err == nil {
		result, err = s.RosterVisibilityAfterWait(ctx, ids, result)
	}
	return ctx, result, err
}

func (s *Server) readPodBindings(ctx context.Context, w http.ResponseWriter, visibility *RosterVisibility) {
	visibility.bindingsRead = true
	httpanswer.DeclareReadBound(w, PodViewReadBound)
	visibility.Bindings, visibility.BindingErr = s.Deps.PodView.Bindings(ctx)
	if err := visibility.BindingErr; err != nil && !errors.Is(err, podview.ErrNoLocations) && !accesslog.ClosedByClient(w, err) {
		s.Log().WarnContext(ctx, "dispatch: cannot read the recorded pod bindings",
			append([]any{"operation", RouteName(ctx)}, apirefusal.LogFields(err)...)...)
	}
}

// RosterVisibilityAfterWait says again which of ids the caller sees, by their projects as ctx carries
// them now and by the pod bindings of before, which it does not wait for again.
func (s *Server) RosterVisibilityAfterWait(ctx context.Context, ids []string, before RosterVisibility) (RosterVisibility, error) {
	result, _, err := s.decideRoster(ctx, ids, before)
	return result, err
}

// decideRoster says which of ids the caller of ctx is told of (ListenerVisibleSessions), by their projects and by the bindings of before. Without
// bindings, podCanAdd is whether a pod could show one of ids to be the caller's own.
func (s *Server) decideRoster(ctx context.Context, ids []string, before RosterVisibility) (result RosterVisibility, podCanAdd bool, err error) {
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return RosterVisibility{}, false, err
	}
	result = before
	if result.Seen, _, err = s.ListenerVisibleSessions(ctx, s.Database(), ids, viewer); err != nil {
		return RosterVisibility{}, false, err
	}
	if s.Deps.PodView == nil || viewer.Person == "" || viewer.Session != "" ||
		!CallerAtOwnSignIn(ctx) && (!viewer.Restricted || viewer.AnyPrivate) ||
		access.SeesEveryRow(viewer) || len(result.Seen) == len(ids) {
		return result, false, nil
	}
	own, err := s.ownPodSessions(ctx, ids, result)
	if !before.bindingsRead {
		return result, len(own) > 0, err
	}
	for _, id := range own {
		result.Seen[id] = true
	}
	return result, false, err
}

// SeesAgent is whether the caller of ctx sees session, by the rule of the list of agents, and the context to go on
// with (AgentRosterVisibility).
func (s *Server) SeesAgent(ctx context.Context, w http.ResponseWriter, session string) (context.Context, bool, error) {
	ctx, visibility, err := s.AgentRosterVisibility(ctx, w, []string{session}, false)
	return ctx, visibility.Seen[session], err
}

var addressedSessionStatement = `select ` + access.AddressedSessionClause("$1::text", "$2")

// MayWriteToAgent is whether the caller of ctx may write to session: a full member to an agent that they see, and a limited
// member to an agent whose answers they then read (access.AddressedSessionClause). It asks by the
// kind that the member has after any wait, and answers the context to go on with too, as SeesAgent does.
func (s *Server) MayWriteToAgent(ctx context.Context, w http.ResponseWriter, session string) (context.Context, bool, error) {
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return ctx, false, err
	}
	if viewer.Open {
		var seen bool
		if ctx, seen, err = s.SeesAgent(ctx, w, session); err != nil {
			return ctx, false, err
		}
		if viewer, err = s.RequestViewer(ctx); err != nil || viewer.Open {
			return ctx, seen, err
		}
	}
	var may bool
	if err := s.Database().QueryRow(ctx, addressedSessionStatement, session, access.VisibilityArgument(viewer)).Scan(&may); err != nil {
		return ctx, false, fmt.Errorf("read whether a limited member may write to session %q: %w", session, err)
	}
	return ctx, may, nil
}

// SeesAgentsAfterWait is which of sessions the caller of ctx sees by the same rule, with the caller's projects read again
// since a wait, and the context that carries them.
func (s *Server) SeesAgentsAfterWait(ctx context.Context, w http.ResponseWriter, sessions ...string) (context.Context, map[string]bool, error) {
	ctx, err := s.CallerAfterWait(ctx)
	if err != nil {
		return ctx, nil, err
	}
	ctx, visibility, err := s.AgentRosterVisibility(ctx, w, sessions, false)
	return ctx, visibility.Seen, err
}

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
