package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// heardTaskBranchHead writes head as the last head heard for branch of repo where branch is the
// branch of a task of its issue's plan at the issue's generation (record.StoredPlan.TaskOfBranch),
// once a writer of a commit to that branch left it there: GitHub's push to it (push), or the merge
// of a pull request into it (merged). A read of the branch that found another head clear or ahead
// then stands no more (record.Store.SetTaskBranchHead), so the merge of a task with no pull request
// of its own waits for a read of the head that writer left. A branch that is no task's, of an issue
// the record does not hold or in another repository than the issue's, writes nothing.
func (e *Engine) heardTaskBranchHead(ctx context.Context, tx pgx.Tx, repo, branch, head string) error {
	key, ok := claim.BranchIssue(branch)
	if !ok {
		return nil
	}
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil || !e.sameRepository(issue.GitHubRepo, repo) {
		return err
	}
	stored, err := e.store.Plan(ctx, tx, key, issue.Generation)
	if err != nil || stored == nil {
		return err
	}
	id, ok := stored.TaskOfBranch(*issue, issue.GitHubRepo, branch)
	if !ok {
		return nil
	}
	return e.store.SetTaskBranchHead(ctx, tx, key, issue.Generation, id, head)
}

// taskBranchRead applies the daemon's read of a task's branch (intake.TaskBranchRead,
// record.TaskBranchRead), which the workflow core asked where the merge of a task with no pull
// request of its own had what finishes it but no read of its branch stood (its read_branch).
//
// It records the read at the head it read: clear where it found nothing ahead of the task's base
// (record.Store.SetTaskBranchRead), ahead where it found commits the base lacks
// (record.Store.SetTaskBranchAhead). Either writes the task's row and so settles the issue: on a
// clear read the core finishes the merge, and on an ahead one it tells the task's merger and the
// owner, once for that head, to open the pull request of the branch and merge it (its
// settleMergeFinish), since the daemon opens none (R12 of dispatch://INFRA-3570). It records only
// where the read still speaks for the branch the merge would finish on: the issue is at the read's
// generation, the task still runs at its merge with no wait and no pull request of its own, and the
// last head heard for the branch is none, the head the read began from (fact.Heard, which the read
// found its own head holds), or the read's own head. A head heard after the read began (a push, a
// merge into the branch) is a commit the read may not have compared, so the read records nothing,
// and the settle it raises (record.SettleIssue) asks the next read where the merge still waits for
// one. A task that left its merge, the end of a join among the ways, records nothing either: the
// read of a branch while no merge waits on it is none the merge may take later.
func (e *Engine) taskBranchRead(ctx context.Context, tx pgx.Tx, fact intake.TaskBranchRead) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil || issue.Generation != fact.Generation {
		return intake.Result{}, err
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return intake.Result{}, err
	}
	task, ok := stored.TaskOf(fact.Task)
	if !ok {
		return intake.Result{}, nil
	}
	waits, err := e.mergeWaitsOnBranch(ctx, tx, *issue, task)
	if err != nil {
		return intake.Result{}, err
	}
	if !waits {
		e.logOnCommit(ctx, "workflow: a read of a task's branch while no merge waits on it records nothing",
			"issue", issue.Key, "task", fact.Task, "state", task.State, "wait", task.StepWait, "head", fact.Head, "ahead", fact.Ahead)
		return intake.Result{}, nil
	}
	if task.BranchHead != "" && task.BranchHead != fact.Head && task.BranchHead != fact.Heard {
		e.logOnCommit(ctx, "workflow: a read of a task's branch began before the last head heard for it; the branch is read again",
			"issue", issue.Key, "task", fact.Task, "read", fact.Head, "heard", task.BranchHead, "readFrom", fact.Heard)
		record.SettleIssue(ctx, issue.Key)
		return intake.Result{}, nil
	}
	if fact.Ahead {
		e.logOnCommit(ctx, "workflow: a read of a task's branch found commits its base lacks; its merger opens the pull request and merges it",
			"issue", issue.Key, "task", fact.Task, "head", fact.Head)
		return intake.Result{}, e.store.SetTaskBranchAhead(ctx, tx, issue.Key, issue.Generation, fact.Task, fact.Head)
	}
	e.logOnCommit(ctx, "workflow: a read of a task's branch found nothing its base lacks; the merge may finish",
		"issue", issue.Key, "task", fact.Task, "head", fact.Head)
	return intake.Result{}, e.store.SetTaskBranchRead(ctx, tx, issue.Key, issue.Generation, fact.Task, fact.Head)
}

// mergeWaitsOnBranch says whether the merge of task, of issue's plan at its generation, waits on
// a read of the task's branch: the task runs at its merge with no wait (a task its merge's gate
// holds has no merger yet) and the record holds no pull request of its own (the workflow core's
// MergesWithNoPull, read on the record).
func (e *Engine) mergeWaitsOnBranch(ctx context.Context, tx pgx.Tx, issue record.Issue, task record.PlanTask) (bool, error) {
	if task.State != record.TaskRunning || task.StepWait != record.StepWaitNone {
		return false, nil
	}
	s, err := e.scopeOf(ctx, tx, issue, task.Task)
	if err != nil || !s.awaitsMerge() {
		return false, err
	}
	own, err := e.store.PullRequestRowOfTask(ctx, tx, task.ID)
	return own == nil, err
}
