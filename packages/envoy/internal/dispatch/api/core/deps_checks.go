package core

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/reposettings"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type ChecksDeps struct {
	CIStamps CIStamps
	// CIEvidence reads Dispatch's CI record, which only the CI-lane intake writes, for the check
	// states settler (checkStatesCIAt), the results routes and the merge bot gate (readCIRecordAt).
	// It writes nothing. Nil reads the record in Store (ciEvidence), as every deployment does; a test
	// sets it to see or fail the reads.
	CIEvidence cievents.HeadsReader
	StagedCI   bool
	// CIRecords reads the listener's CI bucket for the reads of checks that name a CI job, the check
	// states settler, the results routes and the merge bot gate before cutover or after rollback.
	// It is nil where the process has no NATS, and none of these readers writes it.
	CIRecords                    delivery.CIRecords
	CheckStatesCurrentHeadExpiry bool
	// DispatchChecks is the check runs Dispatch writes itself (cievents.DispatchChecks, which the
	// server builds from DISPATCH_VERDICT_APP_ID and the merge window's approval check), which the
	// results routes, the settler and the merge bot gate never count as CI evidence (ciSelect). The
	// zero value still lists the merge window's own runs by name, and no verdict or approval run.
	DispatchChecks cievents.DispatchChecks
	// RepositorySettings are the repositories' settings (cmd/dispatch:
	// DISPATCH_REPOSITORY_SETTINGS): the GitHub ID, default branch, publisher and producers that
	// POST /api/v2/results holds the token of a test report (kind test_report) to. A repository that
	// they do not name sends no report.
	RepositorySettings reposettings.Settings
	// ForwardMergeManualResults is DISPATCH_FORWARD_MERGE_MANUAL_RESULTS. On, the merge bot gate
	// counts no pass at an earlier head of a before_merge check that CI does not prove after a merge
	// of the base into the pull request: the check needs a new result or a recorded carry at the
	// merge commit, and the gate records the carry of the producer's receipt while it waits, so the
	// merger can launch and record that decision (R41). On also ends the merge bot's interim waiver
	// (NoBranchNoResult) for a check that CI does not run, so such a check with no result keeps the
	// pull request out. Off, the gate counts such a check's pass at the head the producer reported
	// for the merge commit (carryManualChecks), and a carry the gate kept while it was on no longer
	// lets the merger start (WorkflowContext).
	ForwardMergeManualResults bool
}

// ciEvidence is the reader of Dispatch's CI record (Deps.CIEvidence): the one deps holds, else the
// record in deps' database.
func (d Deps) CiEvidence() cievents.HeadsReader {
	if d.CIEvidence != nil || d.Store == nil {
		return d.CIEvidence
	}
	return cievents.StoreReader{Queryer: d.Store.Pool}
}

// WorkflowContext is ctx with the settings that a read of a task workflow applies: whether a carry
// the gate kept at a merge of the base lets the merger start (ForwardMergeManualResults,
// workflowstore.WithForwardMergeManualResults). Each path that reads a workflow to decide what may
// start reads it under this context, so they agree: every route (throughLayers), the check states
// settler (settleRound), the merge bot gate (GateReader) and the notice passes.
func (d Deps) WorkflowContext(ctx context.Context) context.Context {
	return workflowstore.WithForwardMergeManualResults(ctx, d.ForwardMergeManualResults)
}
