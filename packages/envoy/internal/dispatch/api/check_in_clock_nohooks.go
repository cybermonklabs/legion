//go:build !testhooks

package api

import (
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/checkins"
)

func checkInClockOf(clock.Clock) checkins.Clock { return nil }
