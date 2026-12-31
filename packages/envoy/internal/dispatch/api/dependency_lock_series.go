package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/metrics"
)

func registerTreeLockSeries(registry *metrics.Registry) core.TreeLockSeries {
	if registry == nil {
		return core.TreeLockSeries{}
	}
	return core.TreeLockSeries{
		RoundsRepeated: registry.NewFixedCounter("envoy_dispatch_tree_lock_rounds_repeated_total",
			"Rounds of issue-tree locks that a dependency write ran again because the graph changed while it waited."),
		Conflicts: registry.NewFixedCounter("envoy_dispatch_tree_lock_conflicts_total",
			"Dependency writes refused with WRITE_CONFLICT because the issue trees they need changed while they locked them, or an issue appeared that they had looked for in vain."),
		Trees: registry.NewFixedHistogram("envoy_dispatch_tree_lock_trees",
			"Issue trees that one dependency write needed, a refused one too.",
			[]float64{0, 1, 2, 4, 8, 16, 32, 64, 128, 256, 512, 1024}),
	}
}

func registerLockBackOffSeries(registry *metrics.Registry) core.LockBackOffSeries {
	if registry == nil {
		return core.LockBackOffSeries{}
	}
	return core.LockBackOffSeries{
		Refusals: registry.NewFixedCounter("envoy_dispatch_lock_back_off_refusals_total",
			"Creates and issue writes refused with WRITE_CONFLICT because they let go of their locks too many times to wait for a lock that they had only tried."),
	}
}
