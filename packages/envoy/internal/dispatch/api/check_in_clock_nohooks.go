//go:build !testhooks

package api

import (
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/checkins"
)

func checkInClockOf(clock.Clock) checkins.Clock { return nil }
