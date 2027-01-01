//go:build !testhooks

package core

import (
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/checkins"
)

type CheckInClockHook struct{}

func (CheckInClockHook) checkInClock(server clock.Clock) checkins.Clock { return server }

func CheckInClockOf(clock.Clock) CheckInClockHook { return CheckInClockHook{} }
