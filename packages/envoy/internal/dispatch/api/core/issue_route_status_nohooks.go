//go:build !testhooks

package core

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// rosterCacheHooks is empty: the production build counts no waiting read.
type rosterCacheHooks struct{}

func (*rosterCacheHooks) BeforeWait() (afterWait func()) { return func() {} }

func (TestHooks) aroundRosterQueue(queue func(*pgx.Batch) *QueuedRouteRoster) func(*pgx.Batch) *QueuedRouteRoster {
	return queue
}

func (TestHooks) aroundStoredRoster(stored func(context.Context, *Server, bool) (RouteRoster, error)) func(context.Context, *Server, bool) (RouteRoster, error) {
	return stored
}
