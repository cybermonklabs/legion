//go:build !testhooks

package api

import "github.com/sjawhar/envoy/clock"

func checkInClockOf(clock.Clock) clock.Clock { return nil }
