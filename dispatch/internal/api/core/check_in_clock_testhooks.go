//go:build testhooks

package core

import (
	"github.com/cybermonklabs/legion/dispatch/internal/checkins"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

// CheckInClockHook moves the clock of the check-ins alone, so a test moves due times without moving
// the database's clock that orders a reminder against posts. Nil is the server's clock.
type CheckInClockHook struct {
	CheckInClock checkins.Clock
}

func (h CheckInClockHook) checkInClock(server clock.Clock) checkins.Clock {
	if h.CheckInClock == nil {
		return server
	}
	return h.CheckInClock
}

func CheckInClockOf(base clock.Clock) CheckInClockHook {
	if base == nil {
		base = clock.Real()
	}
	return CheckInClockHook{CheckInClock: checkins.NewOffsetClock(base)}
}
