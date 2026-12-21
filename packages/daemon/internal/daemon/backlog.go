package daemon

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (r *outbox) stopForBacklog(ctx context.Context, row record.OutboxRow, effect record.BacklogStop) error {
	if r.supervisor == nil {
		return errors.New("backlog stop executor has no claim supervisor")
	}
	pending := func(ctx context.Context) (bool, error) {
		issue, err := r.recordedIssue(ctx, row.Issue)
		return err == nil && issue != nil && issue.Generation == effect.Generation &&
			issue.Tree == effect.Tree && issue.BacklogAt != nil && issue.BacklogAt.Equal(effect.At), err
	}
	stands, err := pending(ctx)
	if err != nil || !stands {
		return err
	}
	// Ask each process at once. A stop can wait for its shim and cleanup; that wait must not
	// delay sending the stop to the other writers of this issue.
	machines := r.claimsOfIssueWhere(row.Issue, func(c supervise.Claim) bool { return !c.RunsNothing() })
	var attempts sync.WaitGroup
	answers := make([]error, len(machines))
	for i, machine := range machines {
		attempts.Go(func() {
			answers[i] = machine.Handle(pg.Worker(ctx, pg.ClassOutbox), supervise.RequestEnd{
				Claim: machine.View().Claim.Token, Reason: "the issue or an ancestor is in Dispatch backlog", CutsTurn: true,
			})
		})
	}
	attempts.Wait()
	if err := errors.Join(answers...); err != nil {
		return err
	}
	if suspender, ok := r.supervisor.deps.Runtime.(runtime.IssueSuspender); ok {
		if err := suspender.SuspendIssue(ctx, row.Issue, effect.Tree, pending); err != nil {
			return err
		}
		r.endPods(ctx, row.Issue)
	}
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update issues set backlog_stopped = true
			where key = $1 and generation = $2 and tree = $3 and backlog_at = $4`, row.Issue,
			int64(effect.Generation), effect.Tree, effect.At)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		return r.records.ReleaseSlot(ctx, tx, row.Issue)
	}); err != nil {
		return err
	}
	_, err = intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("backlog-ended:%d", row.ID), intake.OwedPass{}, r.handlers...)
	return err
}
