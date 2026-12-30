package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

type DeliveryDepsInput struct {
	// MergeWindowRepos is the repositories the merge window runs for, as the boot reads
	// DISPATCH_MERGE_WINDOW_REPOS, and none where the window does not run (cmd/dispatch's main):
	// Deps.Attributor owes the window a read of an open pull request of one of them whose link an
	// issue write changes (delivery.Attributor.WithMergeWindow), and the tail route serves these
	// alone (Deps.MergeWindowRepos). None is the window off.
	MergeWindowRepos []string
	// MergeWindowQueueCaps is each repository's merge queue cap, as the boot reads
	// DISPATCH_MERGE_WINDOW_QUEUE_CAPS (cmd/dispatch's main); a repository it does not name has
	// none. See Deps.MergeWindowQueueCaps.
	MergeWindowQueueCaps mergewindow.QueueCaps
	// ConflictWorker is the production client also used by the merge-window evaluator.
	ConflictWorker *core.ForwardMergeWorker
	// Verification is DISPATCH_VERIFICATION, as the boot reads it (cmd/dispatch's main). See
	// Deps.Verification.
	Verification bool
}

func newDeliveryDeps(input DeliveryDepsInput) core.DeliveryDeps {
	return core.DeliveryDeps{
		Attributor:           delivery.NewAttributor().WithMergeWindow(input.MergeWindowRepos),
		MergeWindowRepos:     input.MergeWindowRepos,
		MergeWindowQueueCaps: input.MergeWindowQueueCaps,
		ConflictWorker:       input.ConflictWorker,
		Verification:         input.Verification,
	}
}
