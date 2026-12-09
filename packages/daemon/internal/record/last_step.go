package record

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// MarkLastStepPassed stores, in the transaction of the pass of the last step of a task, whether the
// issue then had a pull request record, in any state, on ref, the run of that step that passed
// (step_starts.passed_with_pull_request), and keeps ref as the task's last passed run
// (plan_tasks.last_pass_*). A value already stored on ref stays: the first pass of a run decides its
// merge. The move out of the retro reads it (workflow's retroDecision), not the pull request record
// at that move, so a record put or removed during the retro changes nothing. A run with no plan
// rows stores the value on its run alone; a run whose stored task is missing is an error.
func (s *Postgres) MarkLastStepPassed(ctx context.Context, tx pgx.Tx, ref StepRef, pullRequest bool) error {
	if ref.zero() {
		return errNoRun
	}
	tag, err := tx.Exec(ctx, `update step_starts set passed_with_pull_request = coalesce(passed_with_pull_request, $7) where `+runKey,
		ref.keyArgs(pullRequest)...)
	if err != nil {
		return fmt.Errorf("freeze PR presence for %s: %w", ref.describe(), err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("freeze PR presence for %s: the stored run is missing", ref.describe())
	}
	noteRowsWritten(ctx, tag)
	tag, err = tx.Exec(ctx, `update plan_tasks set last_pass_generation = $2, last_pass_place = $4, last_pass_starts = $5
		where issue = $1 and generation = $2 and task = $3`, ref.task.issue, int64(ref.task.generation), ref.task.id, ref.place, ref.starts)
	if err != nil {
		return fmt.Errorf("keep the last passed run of %s: %w", ref.describe(), err)
	}
	if tag.RowsAffected() != 1 {
		var planned bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from issue_plans where issue = $1 and generation = $2)`,
			ref.task.issue, int64(ref.task.generation)).Scan(&planned); err != nil {
			return fmt.Errorf("read whether %s has stored plan rows: %w", ref.describe(), err)
		}
		if planned {
			return fmt.Errorf("keep the last passed run of %s: its stored task is missing", ref.describe())
		}
	}
	noteRowsWritten(ctx, tag)
	return nil
}

// LastStepPassed is what the pass of ref stored (MarkLastStepPassed), nil where none is stored: a
// run whose last step has not passed under a release that writes it, which the caller decides by the
// pull request record as the release before did.
func (s *Postgres) LastStepPassed(ctx context.Context, tx pgx.Tx, ref StepRef) (*bool, error) {
	if ref.zero() {
		return nil, errNoRun
	}
	var present *bool
	if err := tx.QueryRow(ctx, `select passed_with_pull_request from step_starts where `+runKey,
		ref.keyArgs()...).Scan(&present); err != nil {
		return nil, fmt.Errorf("read frozen PR presence for %s: %w", ref.describe(), err)
	}
	return present, nil
}

// LastPassedRun is the run of task's last step at place that passed last (plan_tasks.last_pass_*),
// and whether one is kept: for a task carried to a later generation, the run of the generation it
// passed at, which the task's own runs at the new generation do not hold, so the decision that run
// stored stays the task's (workflow's lastStepRun).
func (s *Postgres) LastPassedRun(ctx context.Context, tx pgx.Tx, task TaskID, place TaskPlace) (Run, bool, error) {
	if task.zero() {
		return Run{}, false, errNoTask
	}
	run, found, err := scanOptionalRun(tx.QueryRow(ctx, `select `+runColumns+` from step_starts
		where issue = $1 and task = $3 and kind = 'step' and place = $4 and (generation, place, starts) =
			(select last_pass_generation, last_pass_place, last_pass_starts from plan_tasks
				where issue = $1 and generation = $2 and task = $3)`,
		task.issue, int64(task.generation), task.id, place.Position))
	if err != nil {
		return Run{}, false, fmt.Errorf("read the last passed run of %s/%s: %w", task.issue, task.id, err)
	}
	return run, found, nil
}
