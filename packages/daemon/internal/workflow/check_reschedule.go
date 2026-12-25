package workflow

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
)

func (e *Engine) checkWakeRescheduled(ctx context.Context, tx pgx.Tx, fact intake.CheckWakeRescheduled) (intake.Result, error) {
	check, err := e.store.ProductionCheckAt(ctx, tx, fact.Issue, fact.OpenedAt)
	if err != nil {
		return intake.Result{}, err
	}
	refuse := func(code, message string) (intake.Result, error) {
		result := refused(code, message)
		result.Unspent = true
		return result, nil
	}
	if check == nil || check.Project != e.cfg.Project || !check.Open() || check.Last || check.LookOpen || check.Looks != fact.Looks {
		return refuse("CHECK_NOT_WAITING", "the named production check is no longer waiting after the given number of completed looks. Read its current state before rescheduling.")
	}
	if check.WakeAt != nil && fact.WakeAt.Equal(*check.WakeAt) {
		return intake.Result{Unspent: true}, nil
	}
	current := check.BoundAt
	if check.WakeAt != nil {
		current = *check.WakeAt
	}
	if !fact.WakeAt.Before(current) || !fact.WakeAt.Before(check.BoundAt) {
		return refuse("CHECK_WAKE_NOT_EARLIER", fmt.Sprintf("the new wake must be before both the next wake at %s and the check's bound at %s.",
			current.Format(time.RFC3339Nano), check.BoundAt.Format(time.RFC3339Nano)))
	}
	if fact.WakeAt.Before(e.now().Add(CheckWakeFloor)) {
		return refuse("CHECK_WAKE_TOO_SOON", fmt.Sprintf("the new wake must be at least %s in the future.", CheckWakeFloor))
	}
	if err := e.store.SetProductionCheckWake(ctx, tx, check.Issue, check.Project, check.OpenedAt, fact.WakeAt); err != nil {
		return intake.Result{}, err
	}
	check.WakeAt = &fact.WakeAt
	if err := e.store.DropUnfencedCheckWakes(ctx, tx, *check); err != nil {
		return intake.Result{}, err
	}
	return intake.Result{}, e.nameWake(ctx, tx, check, "the controller or operator rescheduled the next wake")
}
