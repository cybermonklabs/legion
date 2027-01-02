//go:build !testhooks

package core

import (
	"github.com/cybermonklabs/legion/dispatch/internal/checkins"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

type CheckInClockHook struct{}

func (CheckInClockHook) checkInClock(server clock.Clock) checkins.Clock { return server }

func CheckInClockOf(clock.Clock) CheckInClockHook { return CheckInClockHook{} }
