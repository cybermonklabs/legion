package issuekit

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/metrics"
)

func RegisterTreeLockSeries(registry *metrics.Registry) core.TreeLockSeries {
	if registry == nil {
		return core.TreeLockSeries{}
	}
	return core.TreeLockSeries{
		RoundsRepeated: registry.NewFixedCounter("envoy_dispatch_tree_lock_rounds_repeated_total",
			"Rounds of issue-tree locks that a dependency write ran again because the graph changed while it waited."),
		Conflicts: registry.NewFixedCounter("envoy_dispatch_tree_lock_conflicts_total",
			"Writes refused with WRITE_CONFLICT because what decides their locks kept changing: the issue trees that they need, the projects whose delivery order they move, or the checks of an issue that a reversal writes. An issue that appeared after a write looked for it in vain counts too."),
		Trees: registry.NewFixedHistogram("envoy_dispatch_tree_lock_trees",
			"Issue trees that one dependency write needed, a refused one too.",
			[]float64{0, 1, 2, 4, 8, 16, 32, 64, 128, 256, 512, 1024}),
	}
}
