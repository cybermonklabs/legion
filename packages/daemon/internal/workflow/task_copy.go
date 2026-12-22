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

// startTaskCopy gives s's task its branch at a start of the task at its first step, in the
// transaction that starts it (record.Store.AssignTaskBranch: once, the issue's own branch for the
// first task of the generation to start, else the first give of the task's slug the generation gave
// no task, nor, from the issue's newest next change on, a generation before that change, and the
// issue's own branch again for the one task a later version of a plan of one gives in place of its
// stopped task). A task whose
// branch is not the issue's own, or that needs other tasks, then waits for the join of its needs
// (joinsNeeds): the move that starts it writes the wait (Engine.moveTask), and the start queues the
// task's task_branch row (Engine.start). The task that holds the issue's own branch and needs none
// waits for nothing: the issue_branch row its first step queues makes that branch (gateOpened). So
// the one task of a plan of one takes legion/<KEY> and queues no row. Its callers are the two
// starts of a task at its first step: the start of each ready task (startReady) and the start again
// of a stopped one (startAtFirstStep). A task the plan does not hold is refused, naming it
// (AssignTaskBranch).
//
// The plan it reads after the give is s's plan from then on, and s's walk takes the branch the
// plan's row of the task names (record.PlanTask.BranchOf), so the start's text names the task's
// working copy (standingPart) with no read of its own, and the move that follows reads the branch
// the wait for a join is judged by.
func (e *Engine) startTaskCopy(ctx context.Context, tx pgx.Tx, s *TaskScope) error {
	issue, task := s.issue, s.walk.Task
	if _, err := e.store.AssignTaskBranch(ctx, tx, s.taskID); err != nil {
		return err
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return err
	}
	// AssignTaskBranch refused a task the plan does not hold, in this transaction, so a plan read
	// after it that holds no such task is an error.
	row, ok := stored.TaskOf(task)
	if !ok {
		return fmt.Errorf("start the copy of task %s of %s: its plan holds no such task", task, issue.Key)
	}
	s.plan, s.walk.Branch = stored, row.BranchOf(issue.Key)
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
// wait for ReturnFromChildren; and one of a task whose step waits for a need a later version gave
// it (record.PlanTask.JoinsNeeds) that is not done, whose join is not queued yet (joinHeldNeeds).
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
		joined.BranchOf(issue.Key) != fact.Branch || !slices.Equal(joined.Needs, fact.Needs) || joined.JoinsNeeds && !needsDone(stored, joined) {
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
	// A join a later version's new need made for a running task's next step ends the mark, and
	// hands back the start of that step that the workflow core still owes, where the core moved the
	// task there (record.WithJoinedStart). A start the core never owed, one the engine's own move
	// made, starts below as a first start after its join does.
	if joined.JoinsNeeds {
		if err := e.store.MarkJoinsNeeds(ctx, tx, joined.ID, false); err != nil {
			return intake.Result{}, err
		}
		if err := e.coreEvents.HandBack(record.WithJoinedStart(ctx, issue.Key, fact.Task), tx, issue.Key); err != nil {
			return intake.Result{}, err
		}
		run, ran, err := e.store.LatestRun(ctx, tx, issue.Key, before.walk.stepPlaceOf(before.walk.Place))
		if err != nil {
			return intake.Result{}, err
		}
		if ran && run.Mark == record.RunOpen && run.Ref.Generation() == issue.Generation {
			e.logOnCommit(ctx, "workflow: a task's join of a new need ended, and the core started its held step", "issue", issue.Key, "task", fact.Task)
			return intake.Result{}, nil
		}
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
			// A start that names no claim runs under its role's own token
			// (record.SuperviseRequest.ClaimOf), so that is the claim the refusal names.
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
		if at, ok := record.RunOfStep([]record.Run{run}, issue.Key, step); ok && at.Ref == run.Ref && step.Phase == start.Phase {
			return run, true, nil
		}
	}
	return record.Run{}, false, nil
}
