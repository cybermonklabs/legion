package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// taskBranchRead runs a read of the branch of a task with no pull request of its own
// (record.TaskBranchRead), which the workflow core asked where that task's merge had what finishes
// it but no read of its branch stood (its read_branch): the merge finishes only once the branch
// holds nothing its base lacks, so a commit landed on it after the task's join is never lost.
//
// It first reads the record in one read-only transaction, and finishes without reading GitHub
// where the read would decide nothing: the issue is not recorded or has left the row's generation,
// its plan no longer holds the task, the task does not run or its step waits, or the task has a
// pull request of its own in any state, whose merger merges it or whose close its owner decides.
// Otherwise it reads, in the issue's repository with the implement App (branchClient), the head
// GitHub holds for the task's branch. Where the record names an earlier head heard for the branch
// (record.PlanTask.BranchHead) than the one GitHub holds, GitHub's compare of the two says whether
// GitHub's head holds the heard one: where it does not (GitHub has not yet shown a push the daemon
// heard, or a force push left the heard commit off the branch), the row reads again after the
// runtime's wait (mergeStateWait), since a read of an older head than the one heard is a read the
// workflow would refuse. Then it compares the task's base (record.StoredPlan.BaseOf) with that head,
// once, and judges from that one compare alone. A head that holds nothing the base lacks applies
// Ahead false at that head. A head that holds a commit the base lacks gets the task's pull request
// and its record (recordTaskPullRequest: the one open on the branch onto the base already, else one
// opened), and the read applies Ahead with that pull request's number, so an ahead answer always
// names a pull request the record holds. A base that came to hold the head after the compare is
// GitHub's refusal of the open, which fails the row: it runs again on its backoff, and its next
// compare finds nothing ahead. Either answer is applied as intake.TaskBranchRead, naming the head
// read and the head heard it holds, under an event id that names the row, so a row run again after
// its finish was lost applies it once. A read or a write of GitHub that fails fails the row, which
// runs again on its backoff.
func (r *outbox) taskBranchRead(ctx context.Context, row record.OutboxRow, payload record.TaskBranchRead) error {
	var issue *record.Issue
	var stored *record.StoredPlan
	var own *record.PullRequest
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if issue, err = r.records.Issue(ctx, tx, row.Issue); err != nil || issue == nil || issue.Generation != payload.Generation {
			return err
		}
		if stored, err = r.records.Plan(ctx, tx, issue.Key, issue.Generation); err != nil {
			return err
		}
		if task, ok := stored.TaskOf(payload.Task); ok {
			own, err = r.records.PullRequestRowOfTask(ctx, tx, task.ID)
		}
		return err
	}); err != nil {
		return fmt.Errorf("read the record of task %s of %s for the read of its branch: %w", payload.Task, row.Issue, err)
	}
	if issue == nil || issue.Generation != payload.Generation {
		r.log.Info("outbox task branch read of an issue the record does not hold at the row's generation; finished without reading",
			"row", row.ID, "issue", row.Issue, "task", payload.Task, "generation", payload.Generation)
		return nil
	}
	task, ok := stored.TaskOf(payload.Task)
	if !ok || task.State != record.TaskRunning || task.StepWait != record.StepWaitNone || own != nil {
		r.log.Info("outbox task branch read of a task whose merge waits on no read of its branch; finished without reading",
			"row", row.ID, "issue", row.Issue, "task", payload.Task, "planned", ok, "state", task.State, "wait", task.StepWait, "ownPullRequest", own != nil)
		return nil
	}
	base, err := stored.BaseOf(*issue, task.Task)
	if err != nil {
		return err
	}
	github, repo, err := r.branchClient(ctx, *issue)
	if err != nil {
		return err
	}
	branch := task.BranchOf(issue.Key)
	read, cancel := context.WithTimeout(ctx, branchRowTimeout)
	defer cancel()
	head, err := ghbranch.Head(read, github, repo, branch)
	if err != nil {
		return fmt.Errorf("read the head of %s, the branch of task %s of %s: %w", branch, task.Task, issue.Key, err)
	}
	if heard := task.BranchHead; heard != "" && heard != head {
		held, err := github.Compare(read, heard, head)
		if err != nil {
			return fmt.Errorf("compare %s, the head heard for %s, with %s, the head GitHub holds: %w", heard, branch, head, err)
		}
		if held.Status != "ahead" && held.Status != "identical" {
			delay := mergeStateLadderWait
			if r.mergeStateWait != nil {
				delay = r.mergeStateWait()
			}
			r.log.Info("outbox task branch read: GitHub's head of the branch does not hold the head the daemon heard; it reads again",
				"row", row.ID, "issue", issue.Key, "task", task.Task, "branch", branch, "head", head, "heard", heard, "status", held.Status, "wait", delay)
			return wait.Until(r.now().UTC().Add(delay), fmt.Sprintf("the read of %s, the branch of task %s of %s, reads again in %s: GitHub holds %s, which does not hold %s, the head the daemon heard (%s)",
				branch, task.Task, issue.Key, delay, head, heard, held.Status))
		}
	}
	comparison, err := github.Compare(read, base, head)
	if err != nil {
		return fmt.Errorf("compare %s at %s with %s on %s: %w", branch, head, base, repo, err)
	}
	r.log.Info("outbox task branch read: GitHub compared the task's branch with its base", "row", row.ID, "issue", issue.Key, "task", task.Task,
		"branch", branch, "base", base, "head", head, "heard", task.BranchHead, "aheadBy", comparison.AheadBy, "status", comparison.Status)
	fact := intake.TaskBranchRead{Issue: issue.Key, Generation: issue.Generation, Task: task.Task, Head: head, Heard: task.BranchHead,
		Ahead: comparison.AheadBy > 0}
	if fact.Ahead {
		pull, err := r.recordTaskPullRequest(ctx, row, github, repo, *issue, task.Task, branch, base)
		if err != nil {
			return fmt.Errorf("record the pull request of task %s of %s, whose branch at %s holds work its base lacks: %w", task.Task, issue.Key, head, err)
		}
		fact.PullRequest = pull.Number
	}
	id := fmt.Sprintf("task-branch-read:%s:%d:%s:%d", issue.Key, issue.Generation, task.Task, row.ID)
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", id, fact, r.handlers...); err != nil {
		return fmt.Errorf("apply the read of the branch of task %s of %s: %w", task.Task, issue.Key, err)
	}
	return nil
}

// recordTaskPullRequest gives task of issue, whose branch the read of row found holding a commit
// base lacks, its pull request on GitHub (pullRequestOfTask: the one open on branch onto base
// already, else one it opens) and records it as the task's own, through the route a read of GitHub
// records a pull request by: the opened its webhook would have carried (intake.OpenedOn), naming
// the repository as that webhook's fact would (heardSpelling), applied through the outbox's handlers
// at the stream's position read just before the open (PullRequestOpened.StreamAt), so the facts
// intake kept for it apply in stream order. The read found the task with no pull request of its own
// in any state, so the opened is no reopen. Its event id names the row and what the read observed,
// the pull request and its head, so a row run again applies the same observation once. The pull
// request is then the task's own without any opened of GitHub's: its merger is given it as the
// workflow gives a task at its merge its own pull request. It answers the pull request as GitHub
// answered it. A spelling or a stream position it cannot read fails the row, as a read of GitHub
// that fails does.
func (r *outbox) recordTaskPullRequest(ctx context.Context, row record.OutboxRow, github githubrest.Client, repo ghrepo.Repository, issue record.Issue, task, branch, base string) (githubrest.PullRequest, error) {
	if r.heardSpelling == nil {
		return githubrest.PullRequest{}, errors.New("task branch read executor has no spelling of the repository GitHub intake hears")
	}
	streamAt := r.streamAt
	if streamAt == nil {
		streamAt = streamPointWithoutConsumers
	}
	at, err := streamAt(ctx)
	if err != nil {
		return githubrest.PullRequest{}, fmt.Errorf("read the stream's position before the open of the pull request of %s: %w", branch, err)
	}
	held, err := r.pullRequestOfTask(ctx, github, repo, issue, task, branch, base)
	if err != nil {
		return githubrest.PullRequest{}, err
	}
	name := r.heardSpelling(issue.GitHubRepo)
	opened := intake.OpenedOn(name, branch, held.Pull)
	opened.StreamAt = at
	id := fmt.Sprintf("task-branch-read-opened:%s:%d:%s:%d:%s#%d:%s", issue.Key, issue.Generation, task, row.ID, name, held.Pull.Number, held.Pull.Head.SHA)
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", id, opened, r.handlers...); err != nil {
		return githubrest.PullRequest{}, fmt.Errorf("record %s#%d, the pull request of task %s of %s: %w", name, held.Pull.Number, task, issue.Key, err)
	}
	return held.Pull, nil
}
