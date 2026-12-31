package workflow

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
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
	issue, _, err := e.checkIssue(ctx, tx, *check)
	if err != nil {
		return intake.Result{}, err
	}
	if record.VerificationParked(issue) {
		return refuse("CHECK_WAKE_PARKED", "the issue's verification is parked. Its production check waits for verification to resume.")
	}
	if check.WakeAt != nil && fact.WakeAt.Equal(*check.WakeAt) {
		return intake.Result{Unspent: true}, nil
	}
	held, err := e.store.CheckHoldRetryQueued(ctx, tx, *check)
	if err != nil {
		return intake.Result{}, err
	}
	if held {
		return refuse("CHECK_WAKE_START_HELD", "a retry to recheck this look's start hold is queued and keeps its time.")
	}
	current := check.BoundAt
	if check.WakeAt != nil {
		current = *check.WakeAt
	}
	if check.FailedLooks > 0 {
		floor := check.RetryNotBefore
		if floor == nil {
			// The failure predates the stored retry floor. Keep the known next wake.
			floor = &current
		}
		if fact.WakeAt.Before(*floor) {
			return refuse("CHECK_WAKE_BACKOFF", fmt.Sprintf("the next retry after a failed look must be at or after %s.",
				floor.UTC().Format(time.RFC3339Nano)))
		}
	}
	if !fact.WakeAt.Before(current) || !fact.WakeAt.Before(check.BoundAt) {
		return refuse("CHECK_WAKE_NOT_EARLIER", fmt.Sprintf("the new wake must be before both the next wake at %s and the check's bound at %s.",
			current.Format(time.RFC3339Nano), check.BoundAt.Format(time.RFC3339Nano)))
	}
	now := e.now()
	if fact.WakeAt.Before(now.Add(CheckWakeFloor)) {
		return refuse("CHECK_WAKE_TOO_SOON", fmt.Sprintf("the new wake must be at least %s in the future.", CheckWakeFloor))
	}
	// Pace overrides at the ordinary first retry interval, across looks of this check.
	const cooldown = CheckLookBound
	accepted, err := e.store.MarkCheckWakeOverride(ctx, tx, *check, now, cooldown)
	if err != nil {
		return intake.Result{}, err
	}
	if !accepted {
		return refuse("CHECK_WAKE_COOLDOWN", fmt.Sprintf("reschedule a check at most once every %s.", cooldown))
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
