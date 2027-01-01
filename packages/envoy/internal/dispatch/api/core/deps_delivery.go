package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type DeliveryDeps struct {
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
	// MergeBotStops is the store of the operators' stops of the merge bot's landings. It is nil
	// without a Store; the settings' member merge_bot and the record of the stops then answer 404
	// FEATURE_OFF.
	MergeBotStops MergeBotStops
	// ConflictWorker is shared with the merge window; repository reads use its same protocol and bound.
	ConflictWorker *ForwardMergeWorker
}

func (deps *DeliveryDeps) SetMergeBot(database *store.Store) {
	if database != nil {
		records := mergebotstore.New(database.Pool)
		deps.MergeBot, deps.MergeBotStops = records, records
	}
}
