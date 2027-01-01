package clocktest_test

import (
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

func TestArmedSinceSubtractsMatchingTimerOccurrences(t *testing.T) {
	t.Parallel()
	first := time.Date(2026, time.December, 29, 0, 0, 0, 0, time.UTC)
	second := first.Add(time.Second)
	for _, row := range []struct {
		name          string
		before, armed []time.Time
		want          []time.Time
	}{
		{name: "no timers"},
		{name: "new timers keep their order", armed: []time.Time{second, first}, want: []time.Time{second, first}},
		{name: "one new occurrence at the same instant", before: []time.Time{first}, armed: []time.Time{first, first, second}, want: []time.Time{first, second}},
		{name: "stopped timer adds nothing", before: []time.Time{first, second}, armed: []time.Time{second}},
		{name: "equal instants in different locations", before: []time.Time{first.In(time.FixedZone("offset", 3600))}, armed: []time.Time{first, second}, want: []time.Time{second}},
	} {
		t.Run(row.name, func(t *testing.T) {
			before, armed := slices.Clone(row.before), slices.Clone(row.armed)
			if got := clocktest.ArmedSince(row.before, row.armed); !slices.Equal(got, row.want) {
				t.Errorf("newly armed timers = %v, want %v", got, row.want)
			}
			if !slices.Equal(row.before, before) || !slices.Equal(row.armed, armed) {
				t.Errorf("timer snapshots changed: before=%v armed=%v", row.before, row.armed)
			}
		})
	}
}
