package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// When a fix starts, each other step of its task that runs or was handed work in the run, and the
// owner in its acceptance, is told of the fix once, by one fix-started row
// (record.CINewsFixStarted): the fix runs, the failure is the fix's, and, for each role but the
// reviewer, where the step pushes until it ends (tellStepsOfFix, tellOwnerOfFix, tellFixStarted).

// tellOwnerOfFix tells the owner, whose acceptance step starts at step while a fix of the task
// reads its job or runs (startNamedStep), of that fix by the fix-started row tellStepsOfFix gives
// each step beside it: the acceptance has no task of its own to name the fix, so the row is its one
// notice of it, naming the owner's branch beside the fix, which the start bound (bindBesideFix). Its
// acceptance is not held by the fix's check. A fix that opens after the acceptance started tells
// the owner at its own start instead.
func (e *Engine) tellOwnerOfFix(ctx context.Context, tx pgx.Tx, issue record.Issue, step standing) error {
	if step.place.Kind != record.PlaceStep {
		return nil
	}
	fix, err := e.store.RunningFix(ctx, tx, issue.Key, issue.Generation, step.place.Task)
	if err != nil || fix == nil || fix.Place == step.place.Place {
		return err
	}
	s, err := e.scopeOf(ctx, tx, issue, step.place.Task)
	if err != nil {
		return err
	}
	w := s.walk
	news, err := e.fixStartedOf(ctx, tx, issue, w, *fix)
	if err != nil {
		return err
	}
	start, err := e.store.StepStarts(ctx, tx, issue.Key, step.place)
	if err != nil {
		return err
	}
	owner, err := e.owningArchitect(ctx, tx, issue)
	if err != nil {
		return err
	}
	return e.tellFixStarted(ctx, tx, issue, w, news, roleRecipient{issue: owner, role: claim.RoleArchitect, row: issue.Key},
		&record.CIReader{Phase: step.at}, start.PushBranch)
}
