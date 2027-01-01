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
	seen   map[string]bool
	every  bool
}

func (r RouteRoster) readBy(ctx context.Context) RouteRoster {
	if viewer, held := ViewerFrom(ctx); held && !access.SeesEveryRow(viewer) {
		r.sight = &rosterSight{viewer: viewer}
	}
	return r
}

func (r RouteRoster) hides(sessionID string) bool {
	return r.sight != nil && r.Lists(sessionID) && !r.sight.seen[sessionID]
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

func (r RouteRoster) agentsOf(shown []RouteAndClaim) []string {
	var ids []string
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

func (r RouteRoster) seeing(ids []string, every bool, read func(ids []string, viewer model.Viewer) (map[string]bool, error)) (RouteRoster, error) {
	if !r.AwaitsSight() || len(ids) == 0 {
		return r, nil
	}
	seen, err := read(ids, r.sight.viewer)
	if err != nil {
		return RouteRoster{}, err
	}
	r.sight = &rosterSight{viewer: r.sight.viewer, seen: seen, every: every}
	return r, nil
}

func (s *Server) visibleAgents(ctx context.Context) func(ids []string, viewer model.Viewer) (map[string]bool, error) {
	return func(ids []string, viewer model.Viewer) (map[string]bool, error) {
		return s.ProjectVisibleSessions(ctx, s.Database(), ids, viewer)
	}
}

// SeeAgentsOf returns roster for an answer that shows those routes and claims and no others. It reads which of their
// agents the caller sees, in one statement that names the listed ones alone; a caller who sees every agent costs none.
// Before it a roster hides every agent from its caller, so an answer that leaves it out shows too little, never too much.
func (s *Server) SeeAgentsOf(ctx context.Context, roster RouteRoster, shown []RouteAndClaim) (RouteRoster, error) {
	return roster.seeing(roster.agentsOf(shown), false, s.visibleAgents(ctx))
}

// SeeAgentsOfIn is SeeAgentsOf for a read that holds tx open, which stays usable where the statement fails.
func (s *Server) SeeAgentsOfIn(ctx context.Context, tx pgx.Tx, roster RouteRoster, shown []RouteAndClaim) (RouteRoster, error) {
	return roster.seeing(roster.agentsOf(shown), false, func(ids []string, viewer model.Viewer) (seen map[string]bool, err error) {
		err = pgx.BeginFunc(ctx, tx, func(savepoint pgx.Tx) error {
			seen, err = s.ProjectVisibleSessions(ctx, savepoint, ids, viewer)
			return err
		})
		return seen, err
	})
}

// SeeEveryAgent returns roster for a read that picks issues by who holds their routes, so that it needs each agent
// before it knows the issues.
func (s *Server) SeeEveryAgent(ctx context.Context, roster RouteRoster) (RouteRoster, error) {
	return roster.seeing(roster.byID, true, s.visibleAgents(ctx))
}

// AwaitsSight reports whether SeeAgentsOf can still read something for an answer from roster.
func (r RouteRoster) AwaitsSight() bool { return r.sight != nil && !r.sight.every }
