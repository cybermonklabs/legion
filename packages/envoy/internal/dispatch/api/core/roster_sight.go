package core

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *Server) sightQuestion(ctx context.Context) sightQuestion {
	return func(ids []string, viewer model.Viewer) (map[string]bool, error) {
		return askListenerSessions(ctx, s.Database(), ids, viewer)
	}
}

// RouteAndClaimOf returns the route and the claim of issue.
func RouteAndClaimOf(issue *displaymodel.IssueSummary) RouteAndClaim {
	return RouteAndClaim{Route: issue.Route, Claim: issue.Claim}
}

// SeeAgentsOf returns roster for an answer that shows those routes and claims and no others, to the caller whom ctx
// names now, or where it names none, to the one whom roster was read for. Before it a roster hides every agent from its
// caller, so an answer that leaves it out shows too little, never too much.
func (s *Server) SeeAgentsOf(ctx context.Context, roster RouteRoster, shown []RouteAndClaim) (RouteRoster, error) {
	return roster.SeeingAgentsOf(ctx, shown, s.sightQuestion(ctx))
}

// SeeAgentsOfIn is SeeAgentsOf for a read that holds tx open, which stays usable where the statement fails.
func (s *Server) SeeAgentsOfIn(ctx context.Context, tx pgx.Tx, roster RouteRoster, shown []RouteAndClaim) (RouteRoster, error) {
	return roster.SeeingAgentsOf(ctx, shown, func(ids []string, viewer model.Viewer) (told map[string]bool, err error) {
		err = pgx.BeginFunc(ctx, tx, func(savepoint pgx.Tx) error {
			told, err = askListenerSessions(ctx, savepoint, ids, viewer)
			return err
		})
		return told, err
	})
}

// SeeEveryAgent returns roster for a read that picks issues by who holds their routes, so that it needs each agent before it
// knows the issues. What the roster shows stays as this read found it, so a page agrees with its picks.
func (s *Server) SeeEveryAgent(ctx context.Context, roster RouteRoster) (RouteRoster, error) {
	if roster.Sight != nil && len(roster.Sessions) != 0 {
		var err error
		if roster, err = roster.Seeing(roster.ByID, s.sightQuestion(ctx)); err != nil {
			return RouteRoster{}, err
		}
	}
	roster.Settled = true
	return roster, nil
}
