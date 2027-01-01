package delivery

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

type DeliveryDepsInput struct {
	// MergeWindowRepos is the repositories the merge window runs for, as the boot reads
	// DISPATCH_MERGE_WINDOW_REPOS, and none where the window does not run (cmd/dispatch's main):
	// Deps.Attributor owes the window a read of an open pull request of one of them whose link an
	// issue write changes (delivery.Attributor.WithMergeWindow). None is the window off.
	MergeWindowRepos []string
	// ConflictWorker is the production client also used by the merge-window evaluator.
	ConflictWorker *core.ForwardMergeWorker
}

func NewDeliveryDeps(input DeliveryDepsInput) core.DeliveryDeps {
	return core.DeliveryDeps{
		Attributor:       delivery.NewAttributor().WithMergeWindow(input.MergeWindowRepos),
		MergeWindowRepos: input.MergeWindowRepos,
		ConflictWorker:   input.ConflictWorker,
	}
}
