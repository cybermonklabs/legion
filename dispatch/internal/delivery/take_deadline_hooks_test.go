//go:build testhooks

package delivery

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

func TestATryToTakeTheDurableEndsAtATestProcesssDeadline(t *testing.T) {
	t.Parallel()
	tuning := tuningFor(t)
	WithTakeDeadline(clock.DeadlineAt(fakeIntakeClock().Now().Add(time.Hour), true))(tuning)
	requireTakeEndsAfter(t, tuning, time.Hour)
}
