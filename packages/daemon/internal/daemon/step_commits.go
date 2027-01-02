package daemon

import (
	"context"
	"fmt"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
)

const stepCommitsDroppedLine = "outbox step record's commits refused by Dispatch and dropped; Dispatch holds the record without them"

func (r *outbox) publishStepCommits(ctx context.Context, row record.OutboxRow, payload record.StepRecord, commits report.StepCommitsWrite) error {
	if err := r.dispatch.PutStepCommits(ctx, row.Issue, payload.ID, commits); err != nil {
		return fmt.Errorf("write the commits of the step record %s of %s: %w", payload.ID, row.Issue, err)
	}
	return nil
}

type stepCommitsRefused struct{ err error }

func (e *stepCommitsRefused) Error() string { return e.err.Error() }

func (e *stepCommitsRefused) Unwrap() error { return e.err }

func (r *outbox) stepCommitsDropped(row record.OutboxRow, id string, cause error) func() {
	return r.refusalDropped(stepCommitsDroppedLine, row, "step", id, cause)
}

func stepCommitsOf(payload record.StepRecord) (report.StepCommitsWrite, bool) {
	commits := report.StepCommitsWrite{StepIdentity: stepIdentityOf(payload),
		StartCommit: payload.StartCommit, EndCommit: payload.EndCommit}
	return commits, commits.StartCommit != nil || commits.EndCommit != nil
}
