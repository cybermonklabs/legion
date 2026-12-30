//go:build !testhooks

package api

import "github.com/sjawhar/envoy/clock"

// checkInClockOf is nil outside a testhooks build, so check-ins are judged by the server's clock.
func checkInClockOf(clock.Clock) clock.Clock { return nil }
