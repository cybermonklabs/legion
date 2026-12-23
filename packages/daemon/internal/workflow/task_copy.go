package workflow

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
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
	s, err := e.scopeAgain(ctx, tx, before)
	if err != nil {
		return intake.Result{}, err
	}
	w := s.walk
	role := w.endingRole(w.placePhase())
	e.logOnCommit(ctx, "workflow: a task's join ended, and its step starts", "issue", issue.Key, "tree", issue.Tree, "task", fact.Task,
		"place", placeWords(w.Place), "role", role, "branch", fact.Branch, "needs", fact.Needs, "conflicts", fact.Conflicts, "unmerged", fact.Unmerged)
	// The new entry has not started. Recount on the join's scope so an App review of
	// the previous entry cannot return between clearing the wait and raising the entry.
	if s.reviewRoundStands() {
		if err := e.recountAfterAttestation(ctx, tx, before); err != nil {
			return intake.Result{}, err
		}
	}
	return intake.Result{}, e.startWaited(ctx, tx, s, role, joined.WaitedStart, startMarks{})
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
