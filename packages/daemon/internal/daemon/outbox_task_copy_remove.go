package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// removeTaskCopy removes the working copy of a task that a later version of the plan of the row's
// issue removed (record.TaskCopyRemove): the jj workspace on the task's branch beside the issue's
// own working copy on the daemon's host (workspace.TaskLocation), and nothing else. Four fences
// come first.
//
// A runtime that provisions each claim's workspace in its pod made the copy on the issue's pod
// disk, which the daemon does not reach: the row finishes without acting, as removeWorkspace does,
// and the copy goes with that disk.
//
// A task of the plan the issue runs now that holds the branch (record.StoredPlan.TaskOfBranch)
// works in that copy: a generation gives a name to one task, but a later generation gives the
// names of an earlier one again, so a late row finishes without acting.
//
// The process of the removed task's step may still work in the copy: the row waits while a
// step_stop row queued before it, the stop of that step (workflow's stopTask), is still in the
// outbox (record.Store.StepStopQueued), since a lifecycle row that backs off holds none of its
// issue's later rows back. It waits too while a claim of the issue that is not over holds a pending
// delivery on the branch (supervise.Delivery.Branch): its turn works in the copy, its task offers
// its role `legion working-copy`, which makes the copy again where it is gone, or its next start
// delivers there. A queued claim keeps its delivery past the end of its session, and its next start
// delivers it, so it holds the removal back too. An over claim (the store's mark claims.over, read
// with the issue's claims, record.Store.IssueClaims, after the machines) is queued with its issue
// out of the workflow for good, which no start will want again, so its delivery holds nothing back,
// as a retired claim's held nothing back before every retired claim became an over one; a claim the
// store holds no row of is not over. The claims of the issue are told from the claim each machine
// last published (supervise.Machine.Published), as claimsOfIssueWhere tells them, so a decision
// another issue's claim has in flight holds no removal; only theirs is read whole
// (supervise.Machine.Claim), which waits out a decision of its own in flight.
//
// The removal takes the issue's turn, then the clone's store lock, which a role's `legion
// working-copy` takes across processes while it makes a task's working copy (workspace.CloneLock),
// as removeWorkspace takes them. A copy that is not there is removed as nothing (workspace.Remove).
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
		// The copy is of the issue's own repository: GitHub's spelling of it, or the record's own for
		// a record written before it carried GitHub's, as TaskOfBranch reads the issue's repository.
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

// overClaimsOf is the set of issue's claims that the store marks over (claims.over, read with the
// issue's claims, record.Store.IssueClaims): each a queued claim whose issue left the workflow for
// good, which holds no role. A claim the store holds no row of is not over.
func (r *outbox) overClaimsOf(ctx context.Context, issue string) (map[claim.Token]bool, error) {
	var claims []record.IssueClaim
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) (err error) {
		claims, err = r.records.IssueClaims(ctx, tx, r.project, issue)
		return err
	}); err != nil {
		return nil, err
	}
	over := make(map[claim.Token]bool)
	for _, c := range claims {
		if c.Over {
			over[c.Token] = true
		}
	}
	return over, nil
}
