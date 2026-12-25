package workflow

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (e *Engine) correctStatuses(ctx context.Context, tx pgx.Tx, issues []record.Issue,
	running map[string]struct{}, trigger string) error {
	swept, err := e.store.SweepStatusWrites(ctx, tx, e.cfg.Project)
	if err != nil {
		return err
	}
	pg.OnCommit(ctx, func() {
		e.log.Debug("workflow: the status repair retired the identities of next changes' todo writes the record passed", "trigger", trigger,
			"swept", swept)
	})
	pendingWrites, err := e.store.PendingStatusWrites(ctx, tx, e.cfg.Project)
	if err != nil {
		return err
	}
	hasPendingWrite := make(map[string]bool, len(pendingWrites))
	for _, row := range pendingWrites {
		hasPendingWrite[row.Issue] = true
	}
	passedOver, pending, accepting := []string{}, []string{}, []string{}
	queued := 0
	for _, issue := range issues {
		if !record.InWorkflow(issue) {
			continue
		}
		want := PhaseStatus(issue.Phase)
		if want == "" || issue.DispatchStatus == "" || record.OutOfWorkflow(issue.DispatchStatus) || issue.DispatchStatus == want {
			continue
		}
		if e.cfg.IssueLocks.Accepting(issue.Key) {
			accepting = append(accepting, issue.Key)
			continue
		}
		if _, runs := running[issue.Tree]; !runs {
			passedOver = append(passedOver, issue.Key)
			continue
		}
		if hasPendingWrite[issue.Key] {
			pending = append(pending, issue.Key)
			continue
		}
		if err := e.enqueue(ctx, tx, issue.Key, record.OrdinaryStatusWrite(want, issue.DispatchStatus, "")); err != nil {
			return err
		}
		recorded := issue.DispatchStatus
		if issue.Status != want {
			issue.Status = want
			if err := e.WriteIssue(ctx, tx, issue); err != nil {
				return err
			}
		}
		queued++
		e.logOnCommit(ctx, "workflow: the status repair queues the status of the issue's phase", "issue", issue.Key,
			"phase", issue.Phase, "recorded", recorded, "wrote", want)
	}
	slices.Sort(passedOver)
	slices.Sort(pending)
	slices.Sort(accepting)
	e.logOnCommit(ctx, "workflow: the status repair ran", "trigger", trigger, "queued", queued,
		"passedOver", passedOver, "pending", pending, "accepting", accepting)
	return nil
}

func (e *Engine) statusRepairTick(ctx context.Context, tx pgx.Tx) (intake.Result, error) {
	issues, err := e.store.LiveIssues(ctx, tx, e.cfg.Project)
	if err != nil {
		return intake.Result{}, err
	}
	running, err := record.ReadRunningRoots(ctx, tx, e.store, e.cfg.Project, issues)
	if err != nil {
		return intake.Result{}, err
	}
	if err := e.correctStatuses(ctx, tx, issues, running, "tick"); err != nil {
		return intake.Result{}, err
	}
	if err := e.judgeEachOnChecks(ctx, tx, issues); err != nil {
		return intake.Result{}, err
	}
	if err := e.tellEachStanding(ctx, tx, issues); err != nil {
		return intake.Result{}, err
	}
	return intake.Result{}, e.tellEachMergeUnread(ctx, tx)
}
