package clock_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
)

func TestPassesOverEndsNoSoonerThanTheUncappedCountAndAtItsFirstPass(t *testing.T) {
	t.Parallel()
	const every = 30 * time.Second
	for _, count := range []int{1, 3, 12, 20} {
		uncapped := time.Duration(count) * every
		for _, period := range []time.Duration{2 * time.Second, 3 * time.Second, 7 * time.Second, 29 * time.Second, every, time.Minute} {
			got := clock.PassesOver(count, every, period)
			if period >= every {
				if got != count {
					t.Errorf("%d passes at a %s period count as %d, want them unchanged", count, period, got)
				}
				continue
			}
			if spans := time.Duration(got) * period; spans < uncapped || spans-period >= uncapped {
				t.Errorf("%d passes %s apart are %d passes %s apart, which span %s; want the fewest that span %s", count, every, got, period, spans, uncapped)
			}
		}
	}
}
