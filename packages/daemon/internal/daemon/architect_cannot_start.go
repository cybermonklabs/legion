package daemon

import (
	"cmp"
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (w *workflowRuntime) tellRootArchitectCannotStart(ctx context.Context, tx pgx.Tx, c supervise.Claim) error {
	failed := "its last start failed"
	if c.Budgets.LaunchFailures > 1 {
		failed = fmt.Sprintf("its last %d starts failed", c.Budgets.LaunchFailures)
	}
	return w.tellController(ctx, tx, c.Issue, w.clockNow(), &c.LastReady, c.Role, fmt.Sprintf(
		"The architect of %s cannot start: %s. No other architect hears of it. The last error: %s\n\n"+
			"The daemon goes on trying. Look at the issue, find the cause, and tell the people of the issue. "+
			"When the cause is gone, start the architect at once with `legion controller retry --claim %s`. You need no order for it. "+
			"Other agents of the issue can go on working, so do not delete the issue's actor for this alone. "+
			"The daemon sends no second notice for this issue until its architect was ready again.",
		c.Issue, failed, storetext.FarSideError(cmp.Or(c.LastStartFailure, c.LastDeathCause, "none")), c.Token))
}

func (w *workflowRuntime) tellController(ctx context.Context, tx pgx.Tx, issue string, at time.Time, unlessAfter *time.Time, role claim.Role, reason string) error {
	if first, err := record.PodTroubleTold(ctx, tx, issue, at, unlessAfter); err != nil || !first {
		return err
	}
	row, err := record.NewOutboxRow(issue, record.ControllerNotice{Kind: "worker-died", Role: role, Reason: reason}, w.clockNow())
	if err != nil {
		return err
	}
	return w.records.Enqueue(ctx, tx, row)
}
