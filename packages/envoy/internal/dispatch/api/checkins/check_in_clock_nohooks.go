//go:build !testhooks

package checkins

import (
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/checkins"
)

func ClockOf(clock.Clock) checkins.Clock { return nil }
