package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// deliveryDeps holds the delivery module's part of Deps.
type deliveryDeps struct {
	// Attributor attributes the pull requests a results read or a recorded result reads through
	// for (delivery.Attributor.ReadThroughCommitPulls), owes the merge window the reads of the
	// pull requests whose links an issue write changes (delivery.Attributor.QueueLinkedReads), and
	// marks their head rows after the write (delivery.Attributor.LeaveLinkedHeadsUnread). NewDeps
	// builds it of MergeWindowRepos, so it owes the merge window the reads the process's own
	// Attributor does.
	Attributor *delivery.Attributor
	// MergeWindowRepos is the repositories the merge window runs for in this process, as DepsInput
	// names them, and none where it does not run; MergeWindowQueueCaps is each one's configured cap
	// (DepsInput.MergeWindowQueueCaps). GET /api/v1/merge-window/repos/{owner}/{name}/tail plans
	// the removal of a queue's tail for these repositories alone, with the effective cap: 0 unless
	// the recorded base-branch required checks include merge-window.
	MergeWindowRepos     []string
	MergeWindowQueueCaps mergewindow.QueueCaps
	// MergeBot is the read-only record surface for all four merge-bot reports.
	// It is nil without a Store; those reports then answer 404 FEATURE_OFF.
	MergeBot MergeBotRecords
	// ConflictWorker is shared with the merge window; repository reads use its same protocol and bound.
	ConflictWorker *ForwardMergeWorker
}

// DeliveryDepsInput holds the delivery module's part of DepsInput.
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
	ConflictWorker *ForwardMergeWorker
}

func newDeliveryDeps(input DeliveryDepsInput, database *store.Store) deliveryDeps {
	deps := deliveryDeps{
		Attributor:           delivery.NewAttributor().WithMergeWindow(input.MergeWindowRepos),
		MergeWindowRepos:     input.MergeWindowRepos,
		MergeWindowQueueCaps: input.MergeWindowQueueCaps,
		ConflictWorker:       input.ConflictWorker,
	}
	if database != nil {
		deps.MergeBot = mergebotstore.New(database.Pool)
	}
	return deps
}
