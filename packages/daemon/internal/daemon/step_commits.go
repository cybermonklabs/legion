package daemon

import (
	"context"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The commits of a step record, as the outbox writes them to Dispatch: the commit a step's run
// started at and the one it ended at (record.StepRecord.StartCommit and EndCommit), and the check
// a fix of the task was opened for (FixCheck). Every run of every step writes them, a run that
// takes a fix and one that does not alike, so this file stands below the engine slice that writes
// them: a release that records a commit must be able to publish it.

// publishStepCommits writes the commits payload's run started and ended at, and the check a fix's
// run is of, onto its record on Dispatch, under the row's issue and the record's own id, through the
// record's commits route (dispatch.Client.PutStepCommits), with the run's identity. run sends them
// only once the record's own write was taken, so a Dispatch older than that route still holds the
// record: its router's 404 makes the row wait (execute), and each run of the waiting row sends the
// record's own write again before the commits, which changes nothing Dispatch holds. Its answers
// are decided as a step record's are (publishStepRecord).
func (r *outbox) publishStepCommits(ctx context.Context, row record.OutboxRow, payload record.StepRecord, commits dispatch.StepCommits) error {
	if err := r.dispatch.PutStepCommits(ctx, row.Issue, payload.ID, stepWriteOf(payload), commits); err != nil {
		return fmt.Errorf("write the commits of the step record %s of %s: %w", payload.ID, row.Issue, err)
	}
	return nil
}

// stepCommitsOf is the commits payload names, each "" where it names none, and whether it names
// any: the route takes a commit sent as "" as stating nothing, so a record naming none, or naming
// each as "", has no write of its commits to make.
func stepCommitsOf(payload record.StepRecord) (dispatch.StepCommits, bool) {
	text := func(value *string) string {
		if value == nil {
			return ""
		}
		return *value
	}
	commits := dispatch.StepCommits{StartCommit: text(payload.StartCommit), EndCommit: text(payload.EndCommit), FixCheck: text(payload.FixCheck)}
	return commits, commits != dispatch.StepCommits{}
}
