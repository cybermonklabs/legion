package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/record"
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
// names of an earlier one again, so its validator drops a late row (validateTaskCopyRemove), and
// hands the issue it read here, with whether a step stop queued before the row is still queued.
//
// The process of the removed task's step may still work in the copy: the row waits while a
// step_stop row queued before it, the stop of that step (workflow's stopTask), is still in the
// outbox (record.Store.StepStopQueued), since a lifecycle row that backs off holds none of its
// issue's later rows back. It waits too while a claim of the issue that is not over holds a pending
// delivery on the branch (supervise.Delivery.Branch) because that turn works in the copy. Its task
// offers `legion working-copy --branch <branch>` to make the copy if it is missing. A queued claim
// keeps its pending delivery when its session ends and delivers it on its next start.
// A claim marked over (claims.over, read by record.Store.IssueClaims after the machine reads)
// cannot start again and does not hold the removal back. A claim with no store row is not over.
// The removal identifies the issue's claims from each machine's last published claim
// (supervise.Machine.Published). It waits for in-flight decisions only on that issue's machines
// (supervise.Machine.Claim).
//
// The removal takes the issue's turn, then the clone's store lock (workspace.CloneLock), which
// the role's `legion working-copy` takes across processes when it makes a task's working copy.
// removeWorkspace takes the locks in the same order. If the copy is already gone, removal does
// nothing (workspace.Remove).
func (r *outbox) removeTaskCopy(ctx context.Context, row record.OutboxRow, payload record.TaskCopyRemove, validation taskCopyValidation) error {
	if r.supervisor == nil {
		return errors.New("the removal of a task's working copy has no claim supervisor")
	}
	if r.podsProvision() {
		r.log.Info("outbox removal of a task's working copy on a pod's disk, which the daemon does not reach; finished without acting",
			"row", row.ID, "issue", row.Issue, "task", payload.Task, "branch", payload.Branch)
		return nil
	}
	issue := validation.issue
	if validation.stopping {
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
