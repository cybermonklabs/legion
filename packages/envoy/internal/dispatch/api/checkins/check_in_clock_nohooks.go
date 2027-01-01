//go:build !testhooks

package checkins

import (
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func ClockOf(clock.Clock) core.CheckInClockHook { return core.CheckInClockHook{} }
