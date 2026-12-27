package workflow

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (e *Engine) startTaskCopy(ctx context.Context, tx pgx.Tx, s *TaskScope) (bool, error) {
	issue, task := s.issue, s.walk.Task
	row, ok := s.plan.TaskOf(task)
	if !ok {
		return false, fmt.Errorf("start the copy of task %s of %s: its plan holds no such task", task, issue.Key)
	}
	if !row.PullRequest.IsZero() {
		if row.Branch == "" {
			return false, e.queueTaskPullRequest(ctx, tx, issue, row)
		}
		pr, err := e.store.PullRequestRowOfTask(ctx, tx, s.taskID)
		return pr != nil && pr.State == record.PullRequestOpen, err
	}
	branch, err := e.store.AssignTaskBranch(ctx, tx, s.taskID)
	if err != nil {
		return false, err
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return false, err
	}
	s.plan, s.walk.Branch = stored, branch
	return true, nil
}

const taskPullRequestReadRefused = "task-pull-request-read-refused"

func taskPullRequestReadKey(task record.PlanTask) string {
	return fmt.Sprintf("%s:%d:%s:%d", task.Issue, task.Generation, task.Task, task.PlanVersion)
}

func (e *Engine) refuseTaskPullRequestRead(ctx context.Context, tx pgx.Tx, task record.PlanTask, why string) error {
	fresh, err := e.store.MarkProcessed(ctx, tx, taskPullRequestReadRefused, taskPullRequestReadKey(task))
	if err != nil || !fresh {
		return err
	}
	return e.notice(ctx, tx, task.Issue, record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: why})
}

func (e *Engine) queueTaskPullRequest(ctx context.Context, tx pgx.Tx, issue record.Issue, task record.PlanTask) error {
	refused, err := e.store.Processed(ctx, tx, taskPullRequestReadRefused, taskPullRequestReadKey(task))
	if err != nil || refused {
		return err
	}
	read := record.TaskPullRequestRead{Repo: task.PullRequest.Repo.String(), Number: int(task.PullRequest.Number),
		Generation: issue.Generation, Task: task.Task, PlanVersion: task.PlanVersion}
	queued, err := record.TaskPullRequestReadQueued(ctx, tx, issue.Key, read)
	if err != nil || queued {
		return err
	}
	return e.enqueue(ctx, tx, issue.Key, read)
}

func (e *Engine) taskPullRequestRead(ctx context.Context, tx pgx.Tx, fact intake.TaskPullRequestReadDone) error {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil || issue.Generation != fact.Generation || issue.Phase == phase.Done {
		return err
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
		return err
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return err
	}
	task, ok := stored.TaskOf(fact.Task)
	read := &fact.PullRequestObservation
	if !ok || task.State != record.TaskWaiting || task.Branch != "" || task.PlanVersion != fact.PlanVersion ||
		task.PullRequest.IsZero() || task.PullRequest.Number != int64(read.Number) || !e.sameRepository(task.PullRequest.Repo.String(), read.Repo) {
		return nil
	}
	waiting := func(why string) error {
		return e.refuseTaskPullRequestRead(ctx, tx, task, fmt.Sprintf("Task %s is waiting for %s: %s.", task.Task, task.PullRequest, why))
	}
	switch {
	case read.NotFound:
		return waiting("GitHub answered 404")
	case !e.sameRepository(issue.GitHubRepo, read.BaseRepo):
		return waiting(fmt.Sprintf("GitHub named base repository %q, not %s", read.BaseRepo, issue.GitHubRepo))
	case read.HeadSHA == "" || read.Branch == "":
		return waiting("GitHub did not name both a head commit and a branch")
	case e.forkHead(read.HeadRepo, read.BaseRepo):
		if read.HeadRepo == "" {
			return waiting("GitHub did not name a head repository")
		}
		return waiting(fmt.Sprintf("its head is in fork %s, not %s", read.HeadRepo, issue.GitHubRepo))
	}
	refused, err := e.store.Processed(ctx, tx, taskPullRequestReadRefused, taskPullRequestReadKey(task))
	if err != nil || refused {
		return err
	}
	conflict, err := e.planPullRequestConflict(ctx, tx, issue.Key, []record.PlanTask{task})
	if err != nil {
		return err
	}
	if conflict != nil {
		return e.refuseTaskPullRequestRead(ctx, tx, task, conflict.Reason)
	}
	pr, err := e.replacedPullRequest(ctx, tx, read.Repo, read.Number)
	if err != nil {
		return err
	}
	newRow := pr == nil
	if newRow {
		repo := read.BaseRepo
		if recorded := e.issueNameOf(*issue, repo); recorded != "" {
			repo = recorded
		}
		pr = &record.PullRequest{Issue: issue.Key, Repo: repo, Number: read.Number, Failing: []string{}}
	} else if err := record.TransferTaskPullRequest(ctx, tx, issue.Project, issue.Key, pr); err != nil {
		if errors.Is(err, record.ErrTaskPullRequestOccupied) {
			return waiting(pullRequestRecordedInAnotherProject)
		}
		return err
	}
	observed := pr.State != record.PullRequestMerged && !pr.HeadUpdatedAt.After(read.UpdatedAt)
	if observed {
		pr.Branch, pr.Base, pr.HeadSHA, pr.HeadUpdatedAt, pr.State = read.Branch, read.Base, read.HeadSHA, read.UpdatedAt, read.State
		pr.MergeSHA, pr.MergedAt = read.MergeSHA, read.MergedAt
	}
	if observed && pr.State == record.PullRequestMerged {
		base, err := e.OtherIssueBase(ctx, tx, issue.DefaultBranch, pr)
		if err != nil {
			return err
		}
		pr.MergedIntoIssueBase, pr.MergedAsOwn = base != nil, base == nil
	}
	if newRow {
		// Another project can insert the row after our read. Do not replace its observation
		// or bind the task until this transaction owns the repository-and-number key.
		if err := record.InsertTaskPullRequest(ctx, tx, *pr); err != nil {
			if errors.Is(err, record.ErrTaskPullRequestOccupied) {
				return waiting(pullRequestRecordedInAnotherProject)
			}
			return err
		}
	}
	if err := record.BindTaskPullRequest(ctx, tx, task, pr.Branch, pr.HeadSHA); err != nil {
		return err
	}
	if newRow {
		if err := e.endSlotBindingForNewPullRequest(ctx, tx, *pr); err != nil {
			return err
		}
		if err := e.noteRecorded(ctx, tx, *pr); err != nil {
			return err
		}
		if err := e.store.MarkIssueMoved(ctx, tx, pr.Issue, e.now()); err != nil {
			return err
		}
	} else if err := e.putPullRequest(ctx, tx, *pr); err != nil {
		return err
	}
	if _, err := e.recordDraft(ctx, tx, pr.Repo, pr.Number, read.Draft, read.UpdatedAt, nil); err != nil {
		return err
	}
	e.bindPullRequest(ctx, pr.Repo, pr.Number, pr.Branch)
	if pr.State != record.PullRequestOpen {
		kind := record.NoticeKind("pr-closed-unmerged")
		if pr.State == record.PullRequestMerged {
			kind = "pr-merged"
		}
		return e.notice(ctx, tx, issue.Key, record.Notice{Kind: kind, Role: claim.RoleArchitect,
			Reason: fmt.Sprintf("GitHub shows %s %s before task %s started.", task.PullRequest, pr.State, task.Task)})
	}
	return e.startBoundTask(ctx, tx, *issue)
}

func (e *Engine) startBoundTask(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return err
	}
	trigger := TriggerKind("")
	if issue.Phase == phase.Admitted {
		trigger = TriggerGateOpened
	}
	if err := e.startReady(ctx, tx, issue, stored, trigger, "GitHub confirmed its pull request"); err != nil {
		return err
	}
	if trigger == TriggerGateOpened {
		return e.tellFirstPhase(ctx, tx, issue, nil)
	}
	return nil
}

// taskJoined applies the end of a task's join (intake.TaskJoined) in the fact's transaction: where
// the step of the task waits for this join (the task running at the fact's generation, its step
// waiting for its join, on the branch and with the needs the join read), it writes the needs whose
// merge GitHub refused as a conflict and whether the join branch merged into the task's branch, in
// one write (record.Store.SetJoinResult), ends the wait, and starts the step at the task's place
// through Engine.start, the one place a step starts, with what the start that waited kept
// (record.PlanTask.WaitedStart): so at no commit does the step wait for nothing with nothing of it
// started, and its start raises its entry, or writes that the step waits for its agent where that
// agent runs a step of another task. The task is read as its own scope, never as the task the
// issue's phase derives. Any other end of a join changes nothing: one of a generation the issue
// has left, of a task its plan no longer holds or whose step waits for no join, one onto another
// branch or from other needs, and one of an attempt that is not the task's current one, a row that
// a stop and a later version of the task left behind, whose start again queued a join of its own,
// on the same branch with the same needs or not; and one whose start at its task's place is held
// by its issue's wait on open Dispatch children (record.StartHeldByChildren), whose join and start
// wait for ReturnFromChildren.
func (e *Engine) taskJoined(ctx context.Context, tx pgx.Tx, fact intake.TaskJoined) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil || issue.Generation != fact.Generation {
		return intake.Result{}, err
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return intake.Result{}, err
	}
	joined, ok := stored.TaskOf(fact.Task)
	if !ok {
		return intake.Result{}, nil
	}
	if fact.ReadAttestations {
		return e.attestationJoined(ctx, tx, *issue, stored, joined, fact)
	}
	if joined.State != record.TaskRunning || joined.StepWait != record.StepWaitJoin || joined.JoinAttempt != fact.Attempt ||
		joined.BranchOf(issue.Key) != fact.Branch || !slices.Equal(joined.Needs, fact.Needs) {
		e.logOnCommit(ctx, "workflow: the end of a join the task's step does not wait for changes nothing", "issue", issue.Key, "task", fact.Task,
			"state", joined.State, "wait", joined.StepWait, "branch", joined.BranchOf(issue.Key), "needs", joined.Needs,
			"joined_branch", fact.Branch, "joined_needs", fact.Needs, "attempt", joined.JoinAttempt, "joined_attempt", fact.Attempt)
		return intake.Result{}, nil
	}
	merging, _ := stored.MergingTask()
	before := scopeOfTask(*issue, stored, joined, merging)
	if record.StartHeldByChildren(*issue, stored, fact.Task, before.walk.placePhase()) {
		e.logOnCommit(ctx, "workflow: the end of a join whose start waits on open children changes nothing", "issue", issue.Key, "task", fact.Task,
			"place", placeWords(before.walk.Place), "attempt", fact.Attempt)
		return intake.Result{}, nil
	}
	if stored.TaskAttestations {
		current, ready := stored.JoinInputs(fact.Task)
		// The join runs again with a new attempt (requeueJoin) for either of two reasons. An input
		// went back to its implementer before this join's end was applied (!ready): the step never
		// started, so it joins again with its whole kept start, a person's re-admission included,
		// and the new attempt's row waits until every input has passed again. Or this operation
		// read a source that changed before its fact acquired the lock: the new attempt joins the
		// current passed SHAs, and the old result starts nobody.
		if !ready || fact.Head == "" || !maps.Equal(current, fact.SourceHeads) {
			return intake.Result{}, e.requeueJoin(ctx, tx, *issue, stored, joined)
		}
		for id, head := range fact.Inputs {
			if current[id] != head {
				return intake.Result{}, nil
			}
		}
		if err := e.store.SetJoinedHeads(ctx, tx, issue.Key, issue.Generation, fact.Task, fact.Head, fact.Inputs); err != nil {
			return intake.Result{}, err
		}
	}
	if err := e.store.SetJoinResult(ctx, tx, issue.Key, issue.Generation, fact.Task, fact.Conflicts, fact.Unmerged); err != nil {
		return intake.Result{}, err
	}
	if err := e.store.SetStepWait(ctx, tx, issue.Key, issue.Generation, fact.Task, record.StepWaitNone, nil); err != nil {
		return intake.Result{}, err
	}
	// The task is read again on the issue as it stands now, so that its running steps hold the
	// step whose wait just ended.
	s, err := e.scopeAgain(ctx, tx, before)
	if err != nil {
		return intake.Result{}, err
	}
	w := s.walk
	role := w.endingRole(w.placePhase())
	e.logOnCommit(ctx, "workflow: a task's join ended, and its step starts", "issue", issue.Key, "tree", issue.Tree, "task", fact.Task,
		"place", placeWords(w.Place), "role", role, "branch", fact.Branch, "needs", fact.Needs, "conflicts", fact.Conflicts, "unmerged", fact.Unmerged)
	return intake.Result{}, e.startWaited(ctx, tx, s, role, joined.WaitedStart, startMarks{})
}

// nameStartBranch names the stored task's branch on a start. A start naming no task discovers its
// worker's stored run (startRun). The selected task must belong to this plan; an unknown branch is
// refused instead of guessing a task from a role.
func nameStartBranch(ctx context.Context, tx pgx.Tx, store record.Store, key string, start *record.SuperviseRequest, stored *record.StoredPlan) error {
	if stored == nil {
		var err error
		stored, err = store.Plan(ctx, tx, key, start.Generation)
		if err != nil || stored == nil {
			return err
		}
	}
	own := claim.IssueBranch(key)
	if !slices.ContainsFunc(stored.Tasks, func(task record.PlanTask) bool { return !task.PullRequest.IsZero() || task.BranchOf(key) != own }) {
		return nil
	}
	id := start.PlanTask
	token := start.Claim
	if id == "" {
		issue, err := store.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		if issue != nil {
			run, ran, err := startRun(ctx, tx, store, *issue, *start)
			if err != nil {
				return err
			}
			if ran {
				id, token = run.Ref.Task().String(), run.Claim
			}
		}
	}
	task, ok := stored.TaskOf(id)
	if !ok {
		if token == "" {
			// A start that names no claim runs under its role's own token
			// (record.SuperviseRequest.ClaimOf), so that is the claim the refusal names.
			if project, err := claim.ProjectToken(claim.ProjectOfKey(key)); err == nil {
				token, _ = start.ClaimOf(project, key)
			}
		}
		return fmt.Errorf("the start of the %s of %s in %s: claim %s runs no step of the plan (task %q); its branch is unknown",
			start.Role, key, start.Phase, token, id)
	}
	if !task.PullRequest.IsZero() {
		if task.Branch == "" {
			return fmt.Errorf("the start of task %s of %s has no bound pull request branch", task.Task, key)
		}
		start.Branch = record.PullRequestCopyBranch(key, task.Task)
		return nil
	}
	if branch := task.BranchOf(key); branch != own {
		start.Branch = branch
	}
	return nil
}

func (e *Engine) bindPullRequest(ctx context.Context, repo string, number int, branch string) {
	if e.cfg.BoundPullRequest != nil {
		e.cfg.BoundPullRequest(ctx, repo, number, branch)
	}
}

// startRun is the run a start of start.Role in start.Phase that names no task works, and true: the
// run of issue the claim it runs under runs (record.Store.RunOfClaim: its open run, else its latest
// run at the issue's generation), the claim it names, or for a start that names no claim the role's
// own token, the claim such a start runs under (record.SuperviseRequest.ClaimOf); only where that run
// is the role's (record.Run.Role) and runs a step of the start's phase, its running step at the run's
// place (record.Issue.Running). It is false where none is: a role that works no run now, whose
// start names no task of the plan.
func startRun(ctx context.Context, tx pgx.Tx, store record.Store, issue record.Issue, start record.SuperviseRequest) (record.Run, bool, error) {
	token := start.Claim
	if token == "" {
		project, err := claim.ProjectToken(issue.Project)
		if err != nil {
			return record.Run{}, false, err
		}
		if token, err = start.ClaimOf(project, issue.Key); err != nil {
			return record.Run{}, false, err
		}
	}
	run, ran, err := claimRun(ctx, store, tx, issue, token)
	if err != nil || !ran || run.Role != start.Role {
		return record.Run{}, false, err
	}
	for _, step := range issue.Running {
		if step.Place.StepPlace(step.Task) == run.Ref.Place() && step.Phase == start.Phase {
			return run, true, nil
		}
	}
	return record.Run{}, false, nil
}
