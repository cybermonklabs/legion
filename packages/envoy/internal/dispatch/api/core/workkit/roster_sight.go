package workkit

import (
	"context"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/sightkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type rosterSight struct {
	viewer model.Viewer
	told   map[string]bool
}

type SightQuestion func(ids []string, viewer model.Viewer) (told map[string]bool, err error)

func (r RouteRoster) ReadBy(ctx context.Context) RouteRoster {
	viewer, held := sightkit.ViewerFrom(ctx)
	if !held {
		return r
	}
	r.Sight = nil
	if !access.SeesEveryRow(viewer) {
		r.Sight = &rosterSight{viewer: viewer}
	}
	return r
}

func (r RouteRoster) hides(sessionID string) bool {
	return r.Sight != nil && r.Lists(sessionID) && !r.Sight.told[sessionID]
}

// RouteAndClaim names the agents that an answer shows for one issue or ask: the holder of its route and the session
// that claimed it.
type RouteAndClaim struct {
	Route *string           `json:"-" dispatch:"private"`
	Claim *model.IssueClaim `json:"-" dispatch:"private"`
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

func (r RouteRoster) Seeing(ids []string, ask SightQuestion) (RouteRoster, error) {
	told, err := ask(ids, r.Sight.viewer)
	if err != nil {
		return RouteRoster{}, err
	}
	r.Sight = &rosterSight{viewer: r.Sight.viewer, told: told}
	return r, nil
}

func (r RouteRoster) SeeingAgentsOf(ctx context.Context, shown []RouteAndClaim, ask SightQuestion) (RouteRoster, error) {
	if r.Settled {
		return r, nil
	}
	r = r.ReadBy(ctx)
	if r.Sight == nil || len(r.Sessions) == 0 || !slices.ContainsFunc(shown, RouteAndClaim.NamesAgent) {
		return r, nil
	}
	return r.Seeing(r.agentsOf(shown), ask)
}

// AwaitsSight reports whether SeeAgentsOf can still read something for an answer from roster.
func (r RouteRoster) AwaitsSight() bool { return r.Sight != nil && !r.Settled }
