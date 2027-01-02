package requestkit

import (
	"context"

	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

type HubClockOf struct {
	Clock clock.Clock `json:"-" dispatch:"private"`
}

func (c HubClockOf) Now() time.Time { return c.Clock.Now().UTC() }

func (c HubClockOf) At(at time.Time, f func()) core.HubTimer {
	return c.Clock.AfterFunc(at.Sub(c.Clock.Now()), f)
}

func NewDeliveryHub(s *core.Server, lifetime context.Context, clock core.HubClock) *core.DeliveryHub {
	return &core.DeliveryHub{Server: s, Clock: clock, Lifetime: lifetime}
}
