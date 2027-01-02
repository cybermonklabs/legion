//go:build testhooks

package core

import (
	"context"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
)

// rosterCacheHooks counts the reads that wait for a fetch or a store of the roster.
type rosterCacheHooks struct {
	waiting atomic.Int32
}

func (h *rosterCacheHooks) BeforeWait() (afterWait func()) {
	h.waiting.Add(1)
	return func() { h.waiting.Add(-1) }
}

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
