package daemon

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// waitHolds compares and ends a declaration under the fact lock before new work is sent. Its
// transaction takes the fact lock, so its connection counts in facts.
func (w *workflowRuntime) waitHolds(ctx context.Context, c supervise.Claim, d supervise.Delivery) (bool, error) {
	var holds bool
	err := store.Transact(pg.InClass(ctx, pg.ClassFacts), w.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := intake.SerializeFacts(ctx, tx); err != nil {
			return err
		}
		id, held, err := w.engine.WaitHoldsSend(ctx, tx, c, d)
		holds = held
		if err != nil || held || id == "" {
			return err
		}
		return w.engine.EndWaitAtSend(ctx, tx, c, d, id)
	})
	return holds, err
}

func (w *workflowRuntime) waitTaskCurrent(ctx context.Context, c supervise.Claim, id string) (bool, error) {
	var current bool
	err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		current, err = w.engine.WaitTaskCurrent(ctx, tx, c, id)
		return err
	})
	return current, err
}

func (r *outbox) startWaits(ctx context.Context, issue record.Issue, token claim.Token, start record.SuperviseRequest) (bool, error) {
	if start.News || start.WaitID != "" || start.Role == claim.RoleArchitect {
		return false, nil
	}
	var waits bool
	err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		run, stands, err := workflow.StandingWait(ctx, r.records, tx, issue, token)
		if err == nil && stands {
			waits = workflow.HandsNoNewWork(*run.Wait, start.Entry, start.ResumeTask, false)
		}
		return err
	})
	return waits, err
}

// A delayed time start is fenced before it creates or resumes a claim, as well as at send.
func (r *outbox) waitTimeCurrent(ctx context.Context, issue string, token claim.Token, id string) (bool, error) {
	var current bool
	err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		run, found, err := r.records.RunOfWait(ctx, tx, issue, id)
		if err != nil || !found || run.Wait == nil || run.Claim != token || run.Wait.EndCause != "its time came" {
			return err
		}
		standing, err := r.records.Issue(ctx, tx, issue)
		if err != nil || standing == nil {
			return err
		}
		cause, err := record.WaitEndCause(ctx, r.records, tx, *standing, run)
		current = err == nil && cause == ""
		return err
	})
	return current, err
}
