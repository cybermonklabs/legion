package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// lastStepRun is the run of the last step of w's task, the run issue walks: that step's whole key
// in step_starts (its task, kind and place, placeOnWalk's key) and its count of starts there now,
// 0 where no start of it is counted. ok is false for a task with no step.
func (e *Engine) lastStepRun(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk) (record.StepPlace, int64, bool, error) {
	if len(w.Steps) == 0 {
		return record.StepPlace{}, 0, false, nil
	}
	place := record.TaskPlace{Kind: record.PlaceStep, Position: len(w.Steps)}.StepPlace(w.Task)
	start, err := e.store.StepStarts(ctx, tx, issue.Key, place)
	return place, start.Starts, err == nil, err
}

// storeMergeDecision stores on issue's own record whether it has a pull request record, pr, in any
// state, now that its task's last step passed on w, with the run of that step it is written at
// (record.LastStepPass): the decision of the merge its retro's end reads (retroDecision). The pass
// of the last step is its one writer at run time (transition), whether that pass moves the issue
// into the retro (arrive) or into the hold before it (holdBeforeRetro); no other move into the
// retro writes it, so a merger's move back from merging and the start of a held retro find the
// value that pass wrote.
func (e *Engine) storeMergeDecision(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, pr *record.PullRequest) error {
	run, starts, ok, err := e.lastStepRun(ctx, tx, issue, w)
	if err != nil || !ok {
		return err
	}
	return e.store.MarkLastStepPassed(ctx, tx, issue.Key, record.LastStepPass{PullRequest: pr != nil, Run: run, Starts: starts})
}

// retroDecision is whether the end of issue's retro, on w, moves it to its merge: whether the
// issue had a pull request record when its task's last step passed (storeMergeDecision, or the
// migration that filled the value for the issues whose last step had passed at the upgrade), read
// only while the current run of that last step is the run the value names: the issue's current
// task has the task id the value names, and that task's last step the same kind, place and count
// of starts, all read in this transaction. A task of another id that stands in place of a stopped
// one is another run even at the same place and count, and so is a run of the last step the
// release before started again. Where the run differs, or no value is stored, the decision is the
// pull request record at the move, pr. (The release before moves every retro's end to merging.)
func (e *Engine) retroDecision(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, pr *record.PullRequest) (bool, error) {
	stored, err := e.store.LastStepPassed(ctx, tx, issue.Key)
	if err != nil || stored == nil {
		return pr != nil, err
	}
	run, starts, ok, err := e.lastStepRun(ctx, tx, issue, w)
	if err != nil {
		return false, err
	}
	if !ok || stored.Run != run || stored.Starts != starts {
		return pr != nil, nil
	}
	return stored.PullRequest, nil
}

// passesLastStep says whether a move of issue on trigger into to is the pass of its task's last
// step: a move into the retro by any trigger but a move back, which is a merger's move back out of
// merging and passes no step.
func passesLastStep(trigger TriggerKind, to phase.Phase) bool {
	return to == phase.Retro && trigger != TriggerBackward
}
