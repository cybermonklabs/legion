package issues

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
)

func (run *issueStateRun) settleWhatItCloses(ctx context.Context) error {
	run.closing = run.closes(ctx)
	for _, key := range run.closing {
		if err := issuekit.Of(run.server).SettleIssueBeforeClose(run.outliving, key); err != nil {
			return err
		}
		run.server.Hooks.AfterCloseSettlementForAPI(ctx, key)
	}
	return nil
}

func (run *issueStateRun) closes(ctx context.Context) []string {
	if run.change.DryRun || run.change.Status != "done" {
		return nil
	}
	pool, err := run.server.ReadyPool()
	if err != nil {
		return nil
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil
	}
	defer tx.Rollback(ctx)
	s := &Server{Server: run.server}
	named, err := s.LoadStatusChangeIssue(ctx, tx, run.key, run.change, run.writer, nil)
	if err != nil || named.ClosedAt != nil {
		return nil
	}
	read, err := issuekit.ReadStatusChange(ctx, tx, run.key, run.change)
	if err != nil {
		return nil
	}
	steps, writes, err := VisibleStatusChangeSteps(ctx, tx, run.writer, read, read.Steps(run.change))
	if err != nil {
		return nil
	}
	plan, err := s.JudgeStatusChangePlan(ctx, tx, named, run.change, run.writer, steps, writes, nil)
	if err != nil || plan.Conflict != nil {
		return nil
	}
	var closing []string
	for _, step := range plan.Steps {
		if step.Closes() {
			closing = append(closing, step.Key)
		}
	}
	return closing
}
