//go:build !testhooks

package core

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// TestHooks is empty: the production build has no test hooks to switch on (Deps.TestHooks).
type TestHooks struct{}

func (TestHooks) queueRouteRoster(s *Server, b *pgx.Batch) *queuedRouteRoster {
	return s.queueStoredRouteRoster(b)
}

func (TestHooks) finishRouteRoster(ctx context.Context, s *Server, read *queuedRouteRoster, awaitStorage bool) (RouteRoster, error) {
	return s.finishStoredRouteRoster(ctx, read, awaitStorage)
}

type ServerHooks struct{}
