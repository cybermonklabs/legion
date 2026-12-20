package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// baseAncestryRead reads, for each task of the generation with a passed head its base is not yet
// known to hold, whether the base holds it. One task's answer never stops the others: a base that
// cannot hold the head is that task's "not held", and a transient failure fails the row only once
// every other task is read, so its retry reads that task again.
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
	var transient error
	for _, task := range plan.Tasks {
		if task.PassedHead == "" || task.PassedHeadOnBase == task.PassedHead {
			continue
		}
		base, err := plan.BaseOf(*issue, task.Task)
		if err != nil {
			r.log.Warn("base ancestry read skips a task whose base the plan does not name", "issue", issue.Key, "task", task.Task, "error", err)
			continue
		}
		tip, ok := tips[base]
		if !ok {
			tip, err = ghbranch.Head(ctx, github, repo, base)
			if err == nil {
				tips[base] = tip
			}
		}
		held := false
		if err == nil {
			held, err = ghbranch.Holds(ctx, github, repo, tip, task.PassedHead)
		}
		var answer *githubrest.Answer
		switch {
		case errors.As(err, &answer) && answer.RateLimited:
			// Every later task's read spends the budget the limit holds; the row's retry waits it out.
			return fmt.Errorf("read base ancestry of task %s of %s: %w", task.Task, issue.Key, err)
		case err != nil && !cannotHold(err):
			if transient == nil {
				transient = fmt.Errorf("read base ancestry of task %s of %s: %w", task.Task, issue.Key, err)
			}
			continue
		case !held:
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
	return transient
}

// cannotHold says whether err is GitHub's answer that the base cannot hold the head: the base
// branch is gone (a merged need's branch GitHub deleted), or the compare's 404 for a commit
// GitHub does not have.
func cannotHold(err error) bool {
	var answer *githubrest.Answer
	return ghbranch.NoBranch(err) || errors.As(err, &answer) && answer.Status == http.StatusNotFound
}
