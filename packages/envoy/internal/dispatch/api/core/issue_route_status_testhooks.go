//go:build testhooks

package core

import (
	"context"

	"github.com/jackc/pgx/v5"
)

func (h TestHooks) aroundRosterQueue(queue func(*pgx.Batch) *QueuedRouteRoster) func(*pgx.Batch) *QueuedRouteRoster {
	if h.ListenerRosterUncached {
		return func(*pgx.Batch) *QueuedRouteRoster { return &QueuedRouteRoster{} }
	}
	return queue
}

func (h TestHooks) aroundStoredRoster(stored func(context.Context, *Server, bool) (RouteRoster, error)) func(context.Context, *Server, bool) (RouteRoster, error) {
	if h.ListenerRosterUncached {
		return func(ctx context.Context, s *Server, _ bool) (RouteRoster, error) { return s.ListRouteRoster(ctx), nil }
	}
	return stored
}
