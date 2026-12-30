package api

import (
	"context"

	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type hubClockOf struct{ clock clock.Clock }

func (c hubClockOf) Now() time.Time { return c.clock.Now().UTC() }

func (c hubClockOf) At(at time.Time, f func()) core.HubTimer {
	return c.clock.AfterFunc(at.Sub(c.clock.Now()), f)
}

func newDeliveryHub(s *server, lifetime context.Context, clock core.HubClock) *core.DeliveryHub {
	return &core.DeliveryHub{
		Server: s.Server, Clock: clock, Lifetime: lifetime,
		Dial: func(ctx context.Context) (*pgx.Conn, error) {
			return s.Deps.System.Pool.Dedicated(ctx, store.DeliveryHubListenerApplicationName)
		},
	}
}
