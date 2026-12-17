package daemon

import (
	"context"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The commits of a step record, as the outbox writes them to Dispatch: the commit a step's run
// started at and the one it ended at (record.StepRecord.StartCommit and EndCommit), and the check
// a fix of the task was opened for (FixCheck). The workflow names each commit on a run's record
// where it has one (its startStep and endRun): a start before the issue has a pull request names
// no commit, and neither does an end that no review decision or completion named a commit for
// while the task has no head. A fix's run names its check on each record, whatever commits it
// names. A run that takes a fix and one that does not name their commits alike, so every release
// that records a commit publishes it.

// stepCommitsDroppedLine is the one line that says Dispatch refused the commits of a step record
// for good after it took the record's own write: the record stands in Dispatch, with its
// experiment and its variant where it names them, and names no commit.
const stepCommitsDroppedLine = "outbox step record's commits refused by Dispatch and dropped; Dispatch holds the record without them"

// publishStepCommits writes the commits payload's run started and ended at, and the check a fix's
// run is of, onto its record on Dispatch, under the row's issue and the record's own id, through
// the record's commits route (dispatch.Client.PutStepCommits), with the run's identity. run sends
// them only once the record's own write was taken, so a Dispatch older than that route still holds
// the record: its router's 404 makes the row wait (execute), and each run of the waiting row sends
// the record's own write again before the commits, which changes nothing Dispatch holds. Its
// answers are decided as a step record's are (publishStepRecord), but for a refusal for good, which
// run carries past the record's experiment and variant (stepCommitsRefused).
func (r *outbox) publishStepCommits(ctx context.Context, row record.OutboxRow, payload record.StepRecord, commits dispatch.StepCommits) error {
	if err := r.dispatch.PutStepCommits(ctx, row.Issue, payload.ID, stepWriteOf(payload), commits); err != nil {
		return fmt.Errorf("write the commits of the step record %s of %s: %w", payload.ID, row.Issue, err)
	}
	return nil
}

// stepCommitsRefused is the end of a step record's run in which Dispatch took the record's own
// write and refused its commits for good (recordRefused), and took the experiment and the variant
// where the record names them: run sends that pair after the refusal all the same, then carries the
// refusal back on this. permanentRefusal reads Dispatch's refusal through it, so the row is
// finished refused as any record refused for good is, and finishRefused logs the commits' own
// line (stepCommitsDropped), not the line of a record Dispatch does not hold.
type stepCommitsRefused struct{ err error }

func (e *stepCommitsRefused) Error() string { return e.err.Error() }

func (e *stepCommitsRefused) Unwrap() error { return e.err }

// stepCommitsDropped is the line finishRefused logs once the row of a step record whose commits
// Dispatch refused for good (stepCommitsRefused) is finished: it names the row, its issue, the
// record's id under step, and the status and the code Dispatch refused the commits with
// (refusalDropped, as recordDropped does).
func (r *outbox) stepCommitsDropped(row record.OutboxRow, id string, cause error) func() {
	return r.refusalDropped(stepCommitsDroppedLine, row, "step", id, cause)
}

// stepCommitsOf is the commits payload names and the check a fix's run is of, each "" where it
// names none, and whether it names any: the route takes a field sent as "" as stating nothing, so
// a record naming none, or naming each as "", has no write of its commits to make.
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
