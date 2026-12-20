package daemon

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func (r *outbox) baseAncestryRead(ctx context.Context, row record.OutboxRow, payload record.BaseAncestryRead) error {
	var issue *record.Issue
	var plan *record.StoredPlan
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, err = r.records.Issue(ctx, tx, row.Issue)
		if err != nil || issue == nil || issue.Generation != payload.Generation {
			return err
		}
		plan, err = r.records.Plan(ctx, tx, row.Issue, payload.Generation)
		return err
	}); err != nil {
		return err
	}
	if issue == nil || issue.Generation != payload.Generation || plan == nil {
		return nil
	}
	if !slices.ContainsFunc(plan.Tasks, func(task record.PlanTask) bool {
		return task.PassedHead != "" && task.PassedHeadOnBase != task.PassedHead
	}) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, branchRowTimeout)
	defer cancel()
	github, repo, err := r.branchClient(ctx, *issue)
	if err != nil {
		return err
	}
	tips := make(map[string]string)
	for _, task := range plan.Tasks {
		if task.PassedHead == "" || task.PassedHeadOnBase == task.PassedHead {
			continue
		}
		base, err := plan.BaseOf(*issue, task.Task)
		if err != nil {
			return err
		}
		tip, ok := tips[base]
		if !ok {
			tip, err = ghbranch.Head(ctx, github, repo, base)
			if err != nil {
				return fmt.Errorf("read base %s of %s: %w", base, issue.Key, err)
			}
			tips[base] = tip
		}
		held, err := ghbranch.Holds(ctx, github, repo, tip, task.PassedHead)
		if err != nil {
			return fmt.Errorf("read base ancestry of task %s of %s: %w", task.Task, issue.Key, err)
		}
		if !held {
			continue
		}
		key := fmt.Sprintf("base-ancestry:%s:%d:%s:%d:%s:%s:%s", issue.Key, issue.Generation, task.Task, row.ID, issue.Repo, base, task.PassedHead)
		fact := intake.PassedHeadOnBase{Issue: issue.Key, Generation: issue.Generation, Task: task.Task,
			Head: task.PassedHead, Repo: issue.Repo, Base: base}
		result, err := intake.ApplyFact(ctx, r.pool, "outbox", key, fact, r.handlers...)
		if err != nil {
			return err
		}
		if result.Refusal != nil || result.Unspent {
			return fmt.Errorf("base ancestry fact of task %s of %s was not accepted: %+v", task.Task, issue.Key, result.Refusal)
		}
	}
	return nil
}
