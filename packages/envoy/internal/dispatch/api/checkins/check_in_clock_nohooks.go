//go:build !testhooks

package checkins

import (
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/checkins"
)

func ClockOf(clock.Clock) checkins.Clock { return nil }
