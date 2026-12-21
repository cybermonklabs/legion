package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// ancestryRead is one task the base ancestry read compares: its row as the read's snapshot holds
// it, and its base there (record.StoredPlan.TaskBase).
type ancestryRead struct {
	task record.PlanTask
	base string
}

// baseAncestryRead reads, for each task of the generation whose passed head is a full SHA-1 commit
// id (record.IsSHA1CommitID), whether the task's base holds it at the commit the base stands at:
// the base its own pull request records, else the plan's (record.ReadTaskBase), as the snapshot it
// reads first holds them, with the epoch of each task. A task whose answer is already of that base,
// at that commit, for that head is not compared again. Each answer is applied with the commit it
// was read at and the epoch the snapshot held, so an answer that an event since the snapshot made
// stale is recorded nowhere (workflow's passedHeadOnBase). An answer that the base does not hold
// the head is applied only where the snapshot held an answer, which it clears. One task's answer
// never stops the others: a base that cannot hold the head is that task's "not held", and a
// transient failure fails the row only once every other task is read, so its retry reads that task
// again.
func (r *outbox) baseAncestryRead(ctx context.Context, row record.OutboxRow, payload record.BaseAncestryRead) error {
	var issue *record.Issue
	var reads []ancestryRead
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, err = r.records.Issue(ctx, tx, row.Issue)
		if err != nil || issue == nil || issue.Generation != payload.Generation {
			return err
		}
		plan, err := r.records.Plan(ctx, tx, row.Issue, payload.Generation)
		if err != nil || plan == nil {
			return err
		}
		for _, task := range plan.Tasks {
			if !record.IsSHA1CommitID(task.PassedHead) {
				continue
			}
			own, err := r.records.PullRequestRowOfTask(ctx, tx, task.ID)
			if err != nil {
				return err
			}
			base, err := plan.TaskBase(*issue, task.Task, own)
			if err != nil {
				r.log.Warn("base ancestry read skips a task whose base the record does not name", "issue", issue.Key, "task", task.Task, "error", err)
				continue
			}
			reads = append(reads, ancestryRead{task: task, base: base})
		}
		return nil
	}); err != nil {
		return err
	}
	if issue == nil || issue.Generation != payload.Generation || len(reads) == 0 {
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
	for _, read := range reads {
		task, base := read.task, read.base
		tip, ok := tips[base]
		var err error
		if !ok {
			tip, err = ghbranch.Head(ctx, github, repo, base)
			if err == nil {
				tips[base] = tip
			}
		}
		if err == nil && task.HeldOnBase(issue.Repo, base) && task.PassedHeadOnBaseTip == tip {
			continue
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
		case !held && task.PassedHeadOnBase == "":
			continue
		}
		key := fmt.Sprintf("base-ancestry:%s:%d:%s:%d:%s:%s:%s:%s:%d:%t", issue.Key, issue.Generation, task.Task, row.ID, issue.Repo, base,
			task.PassedHead, tip, task.BaseAncestryEpoch, held)
		fact := intake.PassedHeadOnBase{Issue: issue.Key, Generation: issue.Generation, Task: task.Task,
			Head: task.PassedHead, Repo: issue.Repo, Base: base, Tip: tip, Epoch: task.BaseAncestryEpoch, Held: held}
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
