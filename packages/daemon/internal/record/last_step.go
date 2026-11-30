package record

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// LastStepPass is what the pass of the last step of an issue's task stored on the issue's own
// record (the issues columns last_step_*): whether the issue then had a pull request record, in
// any state, and the run of that step the value was written at (Run: that step's whole key in
// step_starts, its task, kind and place, and its count of starts there). The move out of the
// retro reads the value only while the issue's current task and the current run of its last step
// are the run it names (workflow's retroDecision): a run the release before started again, or a
// task of another id standing in place of a stopped one, is another run, decided by the pull
// request record at the move.
type LastStepPass struct {
	PullRequest bool
	Run         StepEntry
}

// MarkLastStepPassed writes pass onto issue's own record, over whatever an earlier pass wrote: the
// pass of the last step of the issue's task writes it in its own transaction, whether that pass
// moves the issue into the retro or into the hold before it (workflow's transition). Nothing else
// writes the columns but the migration that added them, for the issues whose last step had passed
// at the upgrade (store migration 20261129221754_last_step_pull_request).
func (s *Postgres) MarkLastStepPassed(ctx context.Context, tx pgx.Tx, issue string, pass LastStepPass) error {
	tag, err := tx.Exec(ctx, `update issues set last_step_pull_request = $2, last_step_task = $3, last_step_kind = $4,
		last_step_place = $5, last_step_starts = $6 where key = $1`,
		issue, pass.PullRequest, pass.Run.Place.Task, pass.Run.Place.Kind, pass.Run.Place.Place, pass.Run.Starts)
	if err != nil {
		return fmt.Errorf("store whether %s had a pull request when its last step passed: %w", issue, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("store whether %s had a pull request when its last step passed: no issue %s is recorded", issue, issue)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

// LastStepPassed is what the pass of issue's last step stored (MarkLastStepPassed), nil where
// none is stored: an issue whose last step has not passed under a release that writes it, and an
// issue that is not recorded.
func (s *Postgres) LastStepPassed(ctx context.Context, tx pgx.Tx, issue string) (*LastStepPass, error) {
	var (
		pullRequest *bool
		pass        LastStepPass
	)
	err := tx.QueryRow(ctx, `select last_step_pull_request, coalesce(last_step_task, ''), coalesce(last_step_kind, ''),
		coalesce(last_step_place, 0), coalesce(last_step_starts, 0) from issues where key = $1`, issue).
		Scan(&pullRequest, &pass.Run.Place.Task, &pass.Run.Place.Kind, &pass.Run.Place.Place, &pass.Run.Starts)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read whether %s had a pull request when its last step passed: %w", issue, err)
	}
	if pullRequest == nil {
		return nil, nil
	}
	pass.PullRequest = *pullRequest
	return &pass, nil
}
