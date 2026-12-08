package policy

import (
	"math"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/metrics"
)

// TestTheServedPeriodGaugeKeepsTheNewestPeriod: a process's scheduled loads confirm their periods
// on goroutines of their own, so one period's confirmation can be recorded after a later period's.
// broker_policy_loader_served_period_start_seconds, as NewPolicyGauges exports it, takes the first
// period recorded over its NaN, one before the epoch included, moves to the epoch and to each later
// period, and keeps the newest when an older period, or the same one again, is recorded after it.
// Control: storing each recorded period as it comes moves the gauge back.
func TestTheServedPeriodGaugeKeepsTheNewestPeriod(t *testing.T) {
	t.Parallel()
	// The Current as NewCurrentOn leaves it before its first scheduled load: its gauge reads NaN.
	c := &Current{}
	c.served.Store(math.Float64bits(math.NaN()))
	registry := metrics.New()
	NewPolicyGauges(registry, c)
	const name = "broker_policy_loader_served_period_start_seconds"
	gauge := func() float64 {
		t.Helper()
		text := string(registry.Text(name))
		for line := range strings.SplitSeq(text, "\n") {
			if value, ok := strings.CutPrefix(line, name+" "); ok {
				v, err := strconv.ParseFloat(value, 64)
				if err != nil {
					t.Fatalf("%s reads %q: %v", name, value, err)
				}
				return v
			}
		}
		t.Fatalf("%s has no sample in\n%s", name, text)
		return 0
	}
	const period = 300 * time.Second
	newest := time.Unix(1_800_000_000, 0)
	for _, step := range []struct {
		name     string
		recorded time.Time
		want     time.Time
	}{
		{"a_period_before_the_epoch_over_nan", time.Unix(0, 0).Add(-2 * period), time.Unix(0, 0).Add(-2 * period)},
		{"the_epoch", time.Unix(0, 0), time.Unix(0, 0)},
		{"a_period_before_the_epoch_confirmed_late", time.Unix(0, 0).Add(-period), time.Unix(0, 0)},
		{"a_later_period", newest, newest},
		{"the_previous_period_confirmed_late", newest.Add(-period), newest},
		{"the_same_period_again", newest, newest},
		{"the_next_period", newest.Add(period), newest.Add(period)},
	} {
		c.recordServed(step.recorded)
		if got := gauge(); got != float64(step.want.Unix()) {
			t.Fatalf("after recording %s, %d, the gauge reads %v; want %d", step.name, step.recorded.Unix(), got, step.want.Unix())
		}
	}
}
