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
	result, podCanAdd, err := s.decideRoster(ctx, s.Database(), ids, RosterVisibility{})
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
	return ctx, result, s.addOwnPodSessions(ctx, s.Database(), podCanAdd, result)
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
	result, _, err := s.decideRoster(ctx, s.Database(), ids, before)
	return result, err
}

// decideRoster says which of ids the caller of ctx is told of (ListenerVisibleSessions), by their projects and by the bindings of before. Without
// bindings, podCanAdd holds those of ids that a pod could show to be the caller's own.
func (s *Server) decideRoster(ctx context.Context, q Queryer, ids []string, before RosterVisibility) (result RosterVisibility, podCanAdd []string, err error) {
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return RosterVisibility{}, nil, err
	}
	result = before
	if result.Seen, _, err = s.ListenerVisibleSessions(ctx, q, ids, viewer); err != nil {
		return RosterVisibility{}, nil, err
	}
	if s.Deps.PodView == nil || viewer.Person == "" || viewer.Session != "" ||
		!CallerAtOwnSignIn(ctx) && (!viewer.Restricted || viewer.AnyPrivate) ||
		access.SeesEveryRow(viewer) || len(result.Seen) == len(ids) {
		return result, nil, nil
	}
	if before.bindingsRead {
		return result, nil, s.addOwnPodSessions(ctx, q, ids, result)
	}
	podCanAdd, err = s.ownPodSessions(ctx, q, ids, result)
	return result, podCanAdd, err
}

// ErrPodBindingsUnread is the answer of AgentsSeenIn where it hangs on pod bindings that are not read yet.
var ErrPodBindingsUnread = errors.New("api: the agents that the caller sees hang on pod bindings that are not read yet")

// AgentsSeenIn says which of ids the caller of ctx sees, by the rule of AgentRosterVisibility and as q reads them. It
// never asks for the pod bindings, which can take seconds, so q can be an open transaction. The caller reads them into
// pods with none open (ReadPodBindings) and asks again.
func (s *Server) AgentsSeenIn(ctx context.Context, q Queryer, ids []string, pods RosterVisibility) (map[string]bool, error) {
	result, podCanAdd, err := s.decideRoster(ctx, q, ids, pods)
	if err == nil && len(podCanAdd) > 0 {
		err = ErrPodBindingsUnread
	}
	return result.Seen, err
}

// addOwnPodSessions adds to visibility those of ids that its bindings show to be the caller's own.
func (s *Server) addOwnPodSessions(ctx context.Context, q Queryer, ids []string, visibility RosterVisibility) error {
	own, err := s.ownPodSessions(ctx, q, ids, visibility)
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

var addressedSessionStatement = `select ` + access.AddressedSessionClause("$1::text", "$2")

// MayWriteToAgent is whether the caller of ctx may write to session: a full member to an agent that they see, and a limited
// member to an agent whose answers they then read (access.AddressedSessionClause). It answers the context to go on with too,
// as SeesAgent does.
func (s *Server) MayWriteToAgent(ctx context.Context, w http.ResponseWriter, session string) (context.Context, bool, error) {
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return ctx, false, err
	}
	if viewer.Open {
		return s.SeesAgent(ctx, w, session)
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
	ctx, visibility, err := s.AgentRosterVisibility(ctx, w, sessions, nil)
	return ctx, visibility.Seen, err
}

// ownPodSessions answers the sessions of ids that their projects do not show to the caller and their pod's owner does.
// Without bindings it answers each that a pod's owner could show.
func (s *Server) ownPodSessions(ctx context.Context, q Queryer, ids []string, visibility RosterVisibility) ([]string, error) {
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
	if err := store.AsOwnerIn(ctx, q, store.OwnerReadsAccess, func(q store.Queryer) error {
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
