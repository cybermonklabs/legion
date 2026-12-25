package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (e *Engine) startTaskCopy(ctx context.Context, tx pgx.Tx, s *TaskScope) error {
	issue, task := s.issue, s.walk.Task
	if _, err := e.store.AssignTaskBranch(ctx, tx, s.taskID); err != nil {
		return err
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return err
	}
	row, ok := stored.TaskOf(task)
	if !ok {
		return fmt.Errorf("start the copy of task %s of %s: its plan holds no such task", task, issue.Key)
	}
	s.plan, s.walk.Branch = stored, row.BranchOf(issue.Key)
	return nil
}

func (e *Engine) snapshotTaskInputs(ctx context.Context, tx pgx.Tx, s *TaskScope) error {
	issue, stored, task := s.issue, s.plan, s.walk.Task
	inputs, ready := stored.JoinInputs(task)
	if !ready && stored.TaskAttestations {
		return fmt.Errorf("start task %s of %s: input revisions are not ready", task, issue.Key)
	}
	if err := e.store.SetJoinedHeads(ctx, tx, issue.Key, issue.Generation, task, "", inputs); err != nil {
		return err
	}
	for i := range stored.Tasks {
		if row := &stored.Tasks[i]; row.Task == task {
			row.JoinedHead, row.JoinedInputs = "", inputs
			break
		}
	}
	return nil
}

// StartCarriedTask starts a step on the input revisions the core saved. A restart uses its
// new instructions; a carried step starts with the exact instructions its row kept.
func (e *Engine) StartCarriedTask(ctx context.Context, tx pgx.Tx, issue record.Issue, id string, restart *record.WaitedStart, joinWaited bool) error {
	s, err := e.scopeOf(ctx, tx, issue, id)
	if err != nil {
		return err
	}
	task, _ := s.plan.TaskOf(id)
	if restart == nil {
		restart = &task.WaitedStart
	}
	begun, role, marks := *restart, s.walk.endingRole(s.walk.placePhase()), startMarks{freshSession: restart.StartFresh}
	if joinWaited && unprepared(s.plan, task) {
		pr, err := e.preparedPull(ctx, tx, s, task)
		if err != nil {
			return err
		}
		if pr != nil {
			begun.StartFirst = false
			return e.startWith(ctx, tx, s, role, begun, marks, decidedPull(pr))
		}
		if stopped, err := e.stopUnjoined(ctx, tx, s); err != nil || stopped {
			return err
		}
	}
	return e.startWaited(ctx, tx, s, role, begun, marks)
}

const joinedPullDeadline = 30 * time.Second

func (e *Engine) preparedPull(ctx context.Context, tx pgx.Tx, s TaskScope, task record.PlanTask) (*record.PullRequest, error) {
	if e.cfg.HeadContains == nil || len(task.JoinedInputs) == 0 {
		return nil, nil
	}
	read, cancel := context.WithTimeout(ctx, joinedPullDeadline)
	defer cancel()
	pr, err := e.joinedPull(ctx, read, tx, s, task)
	if err != nil || pr == nil {
		return nil, err
	}
	holds, err := e.cfg.HeadContains(read, pr.Repo, pr.HeadSHA, task.JoinedInputs)
	if err != nil {
		e.logOnCommit(ctx, "workflow: whether a joined task's pull request holds its inputs could not be read; the task stops as one whose branch nobody prepared",
			"issue", s.issue.Key, "task", task.Task, "pullRequest", prName(pr.Repo, pr.Number), "error", err)
		return nil, nil
	}
	if !holds {
		return nil, nil
	}
	return pr, nil
}

func (e *Engine) joinedPull(ctx, read context.Context, tx pgx.Tx, s TaskScope, task record.PlanTask) (*record.PullRequest, error) {
	rows, err := e.store.TaskPullRequestRows(ctx, tx, s.issue.Key)
	if err != nil {
		return nil, err
	}
	var own []record.PullRequest
	for _, row := range rows {
		if row.Task == task.Task && uint64(row.Generation) == s.issue.Generation && row.State == record.PullRequestOpen && row.HeadSHA != "" {
			own = append(own, row)
		}
	}
	if len(own) > 1 {
		numbers := make([]string, 0, len(own))
		for _, row := range own {
			numbers = append(numbers, prName(row.Repo, row.Number))
		}
		e.logOnCommit(ctx, "workflow: a joined task has several open pull requests; none is taken as the one its branch was prepared on",
			"issue", s.issue.Key, "task", task.Task, "branch", task.Branch, "pullRequests", strings.Join(numbers, ", "))
		return nil, nil
	}
	if len(own) == 1 {
		return &own[0], nil
	}
	if e.cfg.OpenPullRequestOn == nil {
		return nil, nil
	}
	branch, err := e.store.AssignTaskBranch(ctx, tx, task.ID)
	if err != nil {
		return nil, err
	}
	found, err := e.cfg.OpenPullRequestOn(read, s.issue.Repo, branch)
	if err != nil {
		e.logOnCommit(ctx, "workflow: the open pull request of a joined task's branch could not be read; the task stops as one whose branch nobody prepared",
			"issue", s.issue.Key, "task", task.Task, "branch", branch, "error", err)
		return nil, nil
	}
	if found == nil || found.HeadSHA == "" {
		return nil, nil
	}
	found.Issue, found.Task, found.Generation, found.State = s.issue.Key, task.Task, int64(s.issue.Generation), record.PullRequestOpen
	if err := e.putPullRequest(ctx, tx, *found); err != nil {
		return nil, err
	}
	row, err := e.replacedPullRequest(ctx, tx, found.Repo, found.Number)
	if err != nil {
		return nil, err
	}
	if row == nil {
		e.logOnCommit(ctx, "workflow: the pull request of a joined task's branch was not found after it was recorded; the task stops as one whose branch nobody prepared",
			"issue", s.issue.Key, "task", task.Task, "pullRequest", prName(found.Repo, found.Number))
	}
	return row, nil
}

func (e *Engine) stopUnjoined(ctx context.Context, tx pgx.Tx, s TaskScope) (bool, error) {
	from, task := s.standsAt(), s.walk.Task
	why := fmt.Sprintf("task %s of %s was stopped before its step %d, which was to start on input commits that nobody joined into the task's branch: "+
		"this release of Legion joins no branch itself, and of the plan's roles only the implementer prepares a branch and opens its pull request. "+
		"Give a later version of the plan that puts the implementer before step %d.",
		task, s.issue.Key, s.walk.Place.Position, plan.PreparationAt(s.plan.Steps[task], planStepOf))
	s.walk.Wait = record.StepWaitJoin
	refusal, err := e.stopTask(ctx, tx, s, why, why, stepStopped, false)
	if err != nil || refusal != nil {
		return false, err
	}
	return true, e.notice(ctx, tx, s.issue.Key, record.Notice{Kind: "task-stopped", Role: claim.RoleArchitect, Phase: from, Reason: why})
}

func (e *Engine) taskJoined(ctx context.Context, tx pgx.Tx, fact intake.TaskJoined) (intake.Result, error) {
	if !fact.ReadAttestations {
		return intake.Result{}, nil
	}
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
	return e.attestationJoined(ctx, tx, *issue, stored, joined, fact)
}

func nameStartBranch(ctx context.Context, tx pgx.Tx, store record.Store, key string, start *record.SuperviseRequest, stored *record.StoredPlan) error {
	if stored == nil {
		var err error
		stored, err = store.Plan(ctx, tx, key, start.Generation)
		if err != nil || stored == nil {
			return err
		}
	}
	own := claim.IssueBranch(key)
	if !slices.ContainsFunc(stored.Tasks, func(task record.PlanTask) bool { return task.BranchOf(key) != own }) {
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
			if project, err := claim.ProjectToken(claim.ProjectOfKey(key)); err == nil {
				token, _ = start.ClaimOf(project, key)
			}
		}
		return fmt.Errorf("the start of the %s of %s in %s: claim %s runs no step of the plan (task %q); its branch is unknown",
			start.Role, key, start.Phase, token, id)
	}
	if branch := task.BranchOf(key); branch != own {
		start.Branch = branch
	}
	return nil
}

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
