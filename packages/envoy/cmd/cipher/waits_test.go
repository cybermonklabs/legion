package main

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func waitMargin() time.Duration { return testwait.Margin() }

func waitsGaveUp(t *testing.T) bool {
	if testwait.UntilGiveUp(t) > 0 {
		return false
	}
	testwait.NoteGaveUp(t)
	return true
}

func endsByItsDeadline[T any](t *testing.T, meter *testwait.StallMeter, what string, start time.Time, deadline time.Duration, ch <-chan T) T {
	t.Helper()
	return testwait.EndsByItsDeadline(t, meter, what, start, deadline, ch)
}

func requireOnTime(t *testing.T, meter *testwait.StallMeter, what string, start time.Time, deadline time.Duration) time.Duration {
	t.Helper()
	return onTimeWithin(t, meter, what, start, deadline, testwait.LateSlack)
}

func onTimeWithin(t *testing.T, meter *testwait.StallMeter, what string, start time.Time, deadline, slack time.Duration) time.Duration {
	t.Helper()
	return testwait.OnTimeWithin(t, meter, what, start, deadline, slack)
}
