package daemon

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func (w *workflowRuntime) waitHolds(ctx context.Context, c supervise.Claim, d supervise.Delivery) (bool, error) {
	var holds bool
	err := store.TransactScoped(ctx, w.pool, "end a declared wait at a send", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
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
	if strings.HasPrefix(id, personWaitPrefix) {
		architect, err := claim.NewToken(c.Project, c.Issue, claim.RoleArchitect)
		if err != nil || c.Token != architect {
			return false, err
		}
		current, err := currentPersonDelivery(ctx, w.dispatch, c.Issue, id, w.clockNow())
		if err != nil || current {
			return current, err
		}
		return false, forgetPersonWord(ctx, w.pool, c.Issue, id)
	}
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

func (r *outbox) waitTimeCurrent(ctx context.Context, issue string, token claim.Token, id string) (bool, error) {
	if strings.HasPrefix(id, personWaitPrefix) {
		architect, err := claim.NewToken(r.project, issue, claim.RoleArchitect)
		if err != nil || token != architect {
			return false, err
		}
		return currentPersonDelivery(ctx, r.dispatch, issue, id, r.now())
	}
	var current bool
	err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		run, found, err := r.records.RunOfWait(ctx, tx, issue, id)
		if err != nil || !found || run.Wait == nil || run.Claim != token || !record.WaitEndWakes(run.Wait.EndCause) {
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
