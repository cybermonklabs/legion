package core

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type rosterSight struct {
	viewer model.Viewer
	told   map[string]bool
	named  map[string]bool
}

type sightQuestion func(ids []string, viewer model.Viewer) (told, named map[string]bool, err error)

func (s *Server) sightQuestion(ctx context.Context) sightQuestion {
	return func(ids []string, viewer model.Viewer) (told, named map[string]bool, err error) {
		return askListenerSessions(ctx, s.Database(), ids, viewer)
	}
}

func sightQuestionIn(ctx context.Context, tx pgx.Tx) sightQuestion {
	return func(ids []string, viewer model.Viewer) (told, named map[string]bool, err error) {
		err = pgx.BeginFunc(ctx, tx, func(savepoint pgx.Tx) error {
			told, named, err = askListenerSessions(ctx, savepoint, ids, viewer)
			return err
		})
		return told, named, err
	}
}

func (r RouteRoster) readBy(ctx context.Context) RouteRoster {
	r.sight = nil
	if viewer, held := ViewerFrom(ctx); held && !access.SeesEveryRow(viewer) {
		r.sight = &rosterSight{viewer: viewer}
	}
	return r
}

func (r RouteRoster) hides(sessionID string) bool {
	return r.sight != nil && r.Lists(sessionID) && !r.sight.told[sessionID]
}

func (r RouteRoster) onlyNamed(sessionID string) bool {
	return r.sight != nil && r.sight.named[sessionID]
}

// RouteAndClaim names the agents that an answer shows for one issue or ask: the holder of its route and the session
// that claimed it.
type RouteAndClaim struct {
	Route *string           `json:"-" dispatch:"private"`
	Claim *model.IssueClaim `json:"-" dispatch:"private"`
}

// RouteAndClaimOf returns the route and the claim of issue.
func RouteAndClaimOf(issue *displaymodel.IssueSummary) RouteAndClaim {
	return RouteAndClaim{Route: issue.Route, Claim: issue.Claim}
}

// NamesAgent reports whether the answer judges a roster for it: it has a route, or a claim of a session.
func (shown RouteAndClaim) NamesAgent() bool {
	return shown.Route != nil || shown.Claim != nil && shown.Claim.Actor.Kind == "session"
}

func (r RouteRoster) agentsOf(shown []RouteAndClaim) []string {
	ids := make([]string, 0, len(shown))
	for _, each := range shown {
		if each.Route != nil {
			ids = append(ids, r.holderOf(*each.Route))
		}
		if each.Claim != nil && each.Claim.Actor.Kind == "session" {
			ids = append(ids, each.Claim.Actor.ID)
		}
	}
	ids = slices.DeleteFunc(ids, func(id string) bool { return !r.Lists(id) })
	slices.Sort(ids)
	return slices.Compact(ids)
}

func (r RouteRoster) seeing(ids []string, ask sightQuestion) (RouteRoster, error) {
	told, named, err := ask(ids, r.sight.viewer)
	if err != nil {
		return RouteRoster{}, err
	}
	r.sight = &rosterSight{viewer: r.sight.viewer, told: told, named: named}
	return r, nil
}

func (r RouteRoster) seeingAgentsOf(ctx context.Context, shown []RouteAndClaim, ask sightQuestion) (RouteRoster, error) {
	if r.settled {
		return r, nil
	}
	r = r.readBy(ctx)
	if r.sight == nil || len(r.Sessions) == 0 || !slices.ContainsFunc(shown, RouteAndClaim.NamesAgent) {
		return r, nil
	}
	return r.seeing(r.agentsOf(shown), ask)
}

// SeeAgentsOf returns roster for an answer that shows those routes and claims and no others, to the caller whom ctx
// names now. It reads which of their agents the caller is told of (ListenerVisibleSessions), in one statement, or two for a
// limited member. They name the listed ones alone, and run for each answer with a route or a claim of a session, also
// where it names none. A caller who sees every agent costs none. Before it a roster hides every agent from its caller, so an answer that leaves it out shows too little,
// never too much.
func (s *Server) SeeAgentsOf(ctx context.Context, roster RouteRoster, shown []RouteAndClaim) (RouteRoster, error) {
	return roster.seeingAgentsOf(ctx, shown, s.sightQuestion(ctx))
}

// SeeAgentsOfIn is SeeAgentsOf for a read that holds tx open, which stays usable where the statement fails.
func (s *Server) SeeAgentsOfIn(ctx context.Context, tx pgx.Tx, roster RouteRoster, shown []RouteAndClaim) (RouteRoster, error) {
	return roster.seeingAgentsOf(ctx, shown, sightQuestionIn(ctx, tx))
}

// SeeEveryAgent returns roster for a read that picks issues by who holds their routes, or for a limited member by who holds
// their claims, so that it needs each agent before it knows the issues. What the roster shows stays as this read found it,
// so a page agrees with its picks.
func (s *Server) SeeEveryAgent(ctx context.Context, roster RouteRoster) (RouteRoster, error) {
	return roster.seeingEveryAgent(s.sightQuestion(ctx))
}

// SeeEveryAgentIn is SeeEveryAgent for a read that holds tx open, which stays usable where the statement fails. It
// goes by the caller whom ctx names now, as SeeAgentsOf does.
func (s *Server) SeeEveryAgentIn(ctx context.Context, tx pgx.Tx, roster RouteRoster) (RouteRoster, error) {
	return roster.readBy(ctx).seeingEveryAgent(sightQuestionIn(ctx, tx))
}

func (r RouteRoster) seeingEveryAgent(ask sightQuestion) (RouteRoster, error) {
	if r.sight != nil && len(r.Sessions) != 0 {
		var err error
		if r, err = r.seeing(r.byID, ask); err != nil {
			return RouteRoster{}, err
		}
	}
	r.settled = true
	return r, nil
}

// AwaitsSight reports whether SeeAgentsOf can still read something for an answer from roster.
func (r RouteRoster) AwaitsSight() bool { return r.sight != nil && !r.settled }
