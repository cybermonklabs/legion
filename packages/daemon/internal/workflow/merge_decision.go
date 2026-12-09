package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// lastStepRun is the run of the last step of s's task whose pass decides the task's merge, and
// whether one is found: the newest run of that step at s's issue (record.Store.LatestRun), where it
// is a run of s's own task; else, for a task carried from an earlier generation, that run only where
// the task's kept last passed run is it (record.Store.LastPassedRun) on a stored walk, and only at
// the issue's generation on a walk with no plan rows. A run of an earlier generation reaches the
// decision through that carried pointer alone. ok is false for a task with no step.
func (e *Engine) lastStepRun(ctx context.Context, tx pgx.Tx, s TaskScope) (record.Run, bool, error) {
	if len(s.walk.Steps) == 0 {
		return record.Run{}, false, nil
	}
	place := record.ReportedPlace(len(s.walk.Steps))
	run, found, err := e.store.LatestRun(ctx, tx, s.issue.Key, place.StepPlace(s.walk.Task))
	if err != nil || !found || run.Ref.Task() == s.taskID {
		return run, found, err
	}
	if !s.walk.Stored {
		return run, run.Ref.Generation() == s.issue.Generation, nil
	}
	passed, carried, err := e.store.LastPassedRun(ctx, tx, s.taskID, place)
	return run, carried && passed.Ref == run.Ref, err
}

// storeMergeDecision stores on the run of the last step of s's task that just passed whether the
// issue has a pull request record, pr, in any state (record.Store.MarkLastStepPassed): the decision
// of the merge its retro's end reads (retroDecision). The pass of the last step is its one writer at
// run time (transition), whether that pass moves the issue into the retro, beside the merge, or into
// the hold before it; no other move into the retro writes it, so a merger's move back from merging
// and the start of a held retro find the value that pass wrote. A run of another generation, or on a
// stored walk of another task, is not the run that passed, and nothing is stored.
func (e *Engine) storeMergeDecision(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest) error {
	place := record.ReportedPlace(len(s.walk.Steps)).StepPlace(s.walk.Task)
	run, found, err := e.store.LatestRun(ctx, tx, s.issue.Key, place)
	if err != nil || !found || run.Ref.Generation() != s.issue.Generation || s.walk.Stored && run.Ref.Task() != s.taskID {
		return err
	}
	return e.store.MarkLastStepPassed(ctx, tx, run.Ref, pr != nil)
}

// retroDecision is whether the end of s's retro moves its task to its merge: whether the issue had a
// pull request record when its task's last step passed (storeMergeDecision), read on the run of that
// last step whose pass decides it (lastStepRun). A task of another id that stands in place of a
// stopped one has a run of its own, and so has a run of the last step the release before started
// again. Where no such run is found, or it stores no value, the decision is the pull request record
// at the move, pr, as the release before decided every retro's end.
func (e *Engine) retroDecision(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest) (bool, error) {
	run, found, err := e.lastStepRun(ctx, tx, s)
	if err != nil || !found {
		return pr != nil, err
	}
	present, err := e.store.LastStepPassed(ctx, tx, run.Ref)
	if err != nil || present == nil {
		return pr != nil, err
	}
	return *present, nil
}
