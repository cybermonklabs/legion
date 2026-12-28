//go:build testhooks

package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
)

type clockedCase struct {
	*causeCase
	clock    *clocktest.Fake
	timers   *clocktest.Fake
	nextPass time.Time
	cfg      causeRigConfig
}

type pathWindow struct {
	from            int
	full, unchanged int64
}

func (c *clockedCase) pathWindow(t *testing.T) pathWindow {
	t.Helper()
	full, unchanged := c.a.registrations(t)
	return pathWindow{from: c.wire.syncRig(t, c.a.sessionConsumerRig), full: full, unchanged: unchanged}
}
