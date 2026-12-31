package api

import (
	"context"

	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

type hubClockOf struct{ clock clock.Clock }

func (c hubClockOf) Now() time.Time { return c.clock.Now().UTC() }

func (c hubClockOf) At(at time.Time, f func()) core.HubTimer {
	return c.clock.AfterFunc(at.Sub(c.clock.Now()), f)
}

func newDeliveryHub(s *server, lifetime context.Context, clock core.HubClock) *core.DeliveryHub {
	return &core.DeliveryHub{Server: s.Server, Clock: clock, Lifetime: lifetime}
}
