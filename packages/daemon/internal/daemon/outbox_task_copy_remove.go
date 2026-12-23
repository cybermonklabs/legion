package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func (r *outbox) removeTaskCopy(ctx context.Context, row record.OutboxRow, payload record.TaskCopyRemove) error {
	if r.supervisor == nil {
		return errors.New("the removal of a task's working copy has no claim supervisor")
	}
	if r.podsProvision() {
		r.log.Info("outbox removal of a task's working copy on a pod's disk, which the daemon does not reach; finished without acting",
			"row", row.ID, "issue", row.Issue, "task", payload.Task, "branch", payload.Branch)
		return nil
	}
	issue, err := r.issue(ctx, row.Issue)
	if err != nil {
		return err
	}
	var stored *record.StoredPlan
	var stopping bool
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if stored, err = r.records.Plan(ctx, tx, issue.Key, issue.Generation); err != nil {
			return err
		}
		stopping, err = r.records.StepStopQueued(ctx, tx, issue.Key, row.ID)
		return err
	}); err != nil {
		return fmt.Errorf("read the plan of %s for the removal of task %s's working copy: %w", issue.Key, payload.Task, err)
	}
	if stored != nil {
		own := issue.GitHubRepo
		if own == "" {
			own = issue.Repo
		}
		if holder, held := stored.TaskOfBranch(issue, own, payload.Branch); held {
			r.log.Info("outbox removal of a task's working copy whose branch a task of the plan holds; finished without acting", "row", row.ID,
				"issue", issue.Key, "task", payload.Task, "branch", payload.Branch, "holder", holder, "generation", issue.Generation)
			return nil
		}
	}
	if stopping {
		return wait.Errorf("the removal of task %s's working copy of %s waits for the stop of the step a stopped task ran, which is still queued", payload.Task, issue.Key)
	}
	var delivering []supervise.Claim
	for _, machine := range r.supervisor.supervised() {
		if machine.Published().Issue != issue.Key {
			continue
		}
		held := machine.Claim()
		if held.Issue == issue.Key && held.Pending != nil && held.Pending.Branch == payload.Branch {
			delivering = append(delivering, held)
		}
	}
	if len(delivering) > 0 {
		over, err := r.overClaimsOf(ctx, issue.Key)
		if err != nil {
			return fmt.Errorf("read the claims of %s for the removal of task %s's working copy: %w", issue.Key, payload.Task, err)
		}
		for _, held := range delivering {
			if !over[held.Token] {
				return wait.Errorf("the removal of task %s's working copy of %s waits for claim %s (%s), whose delivery %s is on %s",
					payload.Task, issue.Key, held.Token, held.State, held.Pending.ID, payload.Branch)
			}
		}
	}
	repo, err := issue.Repository()
	if err != nil {
		return fmt.Errorf("locate the working copy of task %s of %s: %w", payload.Task, issue.Key, err)
	}
	working, err := workspace.Location(r.stateDir, repo, row.Issue)
	if err != nil {
		return fmt.Errorf("locate the working copy of task %s of %s: %w", payload.Task, issue.Key, err)
	}
	taskCopy, err := workspace.TaskLocation(working, payload.Branch)
	if err != nil {
		return fmt.Errorf("locate the working copy of task %s of %s: %w", payload.Task, issue.Key, err)
	}
	issueTurn, releaseIssue := r.provisions.issues.take(working.Dir)
	defer releaseIssue()
	issueTurn.Lock()
	defer issueTurn.Unlock()
	clone, releaseStore := r.provisions.stores.take(taskCopy.Clone, r.acts.CloneLockAcross)
	defer releaseStore()
	if err := r.acts.Remove(ctx, taskCopy, clone, r.removalLines(row.Issue)); err != nil {
		return fmt.Errorf("remove the working copy %s of task %s of %s: %w", taskCopy.Dir, payload.Task, issue.Key, err)
	}
	r.log.Info("outbox removed the working copy of a task the plan removed", "row", row.ID, "issue", issue.Key, "task", payload.Task,
		"branch", payload.Branch, "dir", taskCopy.Dir)
	return nil
}
