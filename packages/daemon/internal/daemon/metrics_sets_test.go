package daemon

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/metrics"
)

func TestDaemonMetricSetsFitCatalogueBounds(t *testing.T) {
	t.Parallel()
	sets := daemonMetricSets(config.Config{})
	withFallback := func(values []string, fallback string) int {
		if slices.Contains(values, fallback) {
			return len(values)
		}
		return len(values) + 1
	}
	counts := map[string]int{
		"outbox": len(sets.OutboxKinds), "phase": len(sets.Phases), "role": len(sets.Roles),
		"route": len(sets.Routes), "frame": withFallback(sets.FrameClasses, "raw"),
		"claim_state": len(sets.ClaimStates), "caller": withFallback(sets.GitHubCallers, "other"),
		"app": withFallback(sets.Apps, "other"),
	}
	bounds := map[string]int{}
	for _, family := range metrics.Catalogue() {
		for _, label := range family.Labels {
			if _, ok := counts[label.FromSet]; !ok {
				continue
			}
			if prev, ok := bounds[label.FromSet]; ok && prev != label.Bound {
				t.Errorf("%s has inconsistent bounds %d and %d", label.FromSet, prev, label.Bound)
			}
			bounds[label.FromSet] = label.Bound
		}
	}
	for name, count := range counts {
		bound, ok := bounds[name]
		if !ok || count == 0 {
			t.Errorf("%s was not enumerated in both sets and catalogue", name)
			continue
		}
		if count > bound {
			t.Errorf("%s has %d values but bound is %d", name, count, bound)
		}
		t.Logf("%s: %d of %d", name, count, bound)
	}
}
