package workflow

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// revision is how a later version rewrites the steps of a task that started (reviseTask): the run
// place of each of its new steps, in order (record.PlanStep.Place), the place the task stands at on
// them, the step at new index keptAt that keeps the running attempt's definition kept, where the
// version gives the step that runs another role (record.PlanStep.Next, nil for none), and whether
// the task starts again at its place (restarts): the version removes the step it runs, whose open
// run then ends, moves a step whose start the core still owes and has not run, whose owed start is
// withdrawn, since the core's obligation names the step's old position, or adds a step after a
// passed task's last (endRemovedRuns, startRevisedStep).
type revision struct {
	places   []int
	at       record.TaskPlace
	kept     *record.PlanStep
	keptAt   int
	restarts bool
}

// reviseTask is the revision of task, a task of stored that started, under fact's version, and
// true; false where the version keeps the task's steps, each with its role, type, agent key and
// join, so the task keeps its stored rows (givenRows) and only its text, needs or merge change.
//
// The old and new steps are aligned by their role and key (coreworkflow.AlignPlanSteps), the
// step the task runs and each step that has a run counted. Each new step that the alignment pairs
// with an old one takes that step's run place, so its open attempt and its earlier runs stay its
// own, and the next attempt of it follows the new definition. Each added step takes a place above
// every place the task's steps hold or its runs used, in any generation. The task stands at the new
// position of the step it stands at. Where the version removes the step the task stands at, the
// task stands at the next new step after it, and for a running task the removal is marked so the
// open run ends; a held or passed task whose last step the version removes stands at its new last
// step. A version that removes the last step of a running task while that step runs is refused:
// no step is left for the task to stand at.
func (e *Engine) reviseTask(ctx context.Context, tx pgx.Tx, fact intake.PlanGiven, stored *record.StoredPlan, task record.PlanTask) (revision, bool, *plan.Refusal, error) {
	at := slices.IndexFunc(fact.Plan.Tasks, func(t plan.Task) bool { return t.ID == task.Task })
	next := planSteps(plan.RolesOf(fact.Plan, e.cfg.Deployment), fact.Issue, fact.Generation, task.Task, plan.StepsOf(fact.Plan.Tasks[at], e.cfg.DefaultSteps))
	old := stored.Steps[task.Task]
	if slices.EqualFunc(old, next, func(a, b record.PlanStep) bool {
		return a.Role == b.Role && a.Type == b.Type && a.AgentKey == b.AgentKey && a.Together == b.Together
	}) {
		return revision{}, false, nil, nil
	}
	runs, err := e.store.Runs(ctx, tx, []string{fact.Issue})
	if err != nil {
		return revision{}, false, nil, err
	}
	top := 0
	started, open := map[int]bool{}, map[int]bool{}
	for _, run := range runs {
		if run.Ref.Task().String() != task.Task || run.Ref.Kind() != record.PlaceStep {
			continue
		}
		top = max(top, run.Ref.Position())
		if run.Ref.Task() == task.ID {
			started[run.Ref.Position()] = true
			open[run.Ref.Position()] = open[run.Ref.Position()] || run.Mark == record.RunOpen
		}
	}
	current := -1
	if task.Place.Kind == record.PlaceStep {
		current = slices.IndexFunc(old, func(step record.PlanStep) bool { return step.Position == task.Place.Position })
	}
	running := task.State == record.TaskRunning
	from := make([]coreworkflow.OldPlanStep, len(old))
	for i, step := range old {
		top = max(top, step.RunPlace())
		from[i] = coreworkflow.OldPlanStep{PlanStepKey: coreworkflow.PlanStepKey{Role: step.Role, Key: step.AgentKey},
			Running: running && i == current, Started: started[step.RunPlace()]}
	}
	to := make([]coreworkflow.PlanStepKey, len(next))
	for i, step := range next {
		to[i] = coreworkflow.PlanStepKey{Role: step.Role, Key: step.AgentKey}
	}
	rev := revision{places: make([]int, len(next)), at: task.Place}
	pending := false
	pairs := coreworkflow.AlignPlanSteps(from, to)
	for _, pair := range pairs {
		switch {
		case pair.Next < 0:
			if current >= 0 && pair.Previous == current {
				pending, rev.restarts = true, running
			}
			continue
		case pair.Previous < 0:
			top++
			rev.places[pair.Next] = top
		default:
			rev.places[pair.Next] = old[pair.Previous].RunPlace()
		}
		if pending || current >= 0 && pair.Previous == current {
			rev.at = record.TaskPlace{Kind: record.PlaceStep, Position: next[pair.Next].Position}
			pending = false
		}
	}
	if pending && !running && len(next) > 0 {
		rev.at = record.TaskPlace{Kind: record.PlaceStep, Position: next[len(next)-1].Position}
		pending = false
	}
	if pending {
		return revision{}, false, &plan.Refusal{Task: task.Task, Reason: fmt.Sprintf(
			"task %s stands at its %s, which this version removes, and the version gives it no step after it: keep that step or add one after it.",
			task.Task, placeWords(task.Place))}, nil
	}
	// A task at its retro or merge is past its steps and its work merges, and that work stands as
	// it is, so a version that adds a step to it is refused. A passed task whose work has not merged
	// runs the first step the version adds after its last, where it starts again.
	for _, pair := range pairs {
		if pair.Previous >= 0 {
			continue
		}
		if task.Place.Kind != record.PlaceStep {
			return revision{}, false, &plan.Refusal{Task: task.Task, Reason: fmt.Sprintf(
				"task %s is past its steps and its work merges, so the %s step this version adds would never run: leave its steps as they are.",
				task.Task, next[pair.Next].Role)}, nil
		}
		if task.State == record.TaskPassed && next[pair.Next].Position > rev.at.Position {
			rev.at, rev.restarts = record.TaskPlace{Kind: record.PlaceStep, Position: next[pair.Next].Position}, true
			break
		}
	}
	// A step whose attempt runs and that the version gives another role keeps that attempt's
	// definition until the attempt's run ends, and takes the version's for its next attempt. The
	// running task starts again at its new place where the step whose start the core still owes
	// moved. An owed start whose step only changed role stays the core's, which starts the new role
	// on it (the engine's StartStep).
	if running && current >= 0 {
		runs := open[old[current].RunPlace()]
		if at, changed := roleChanged(pairs, old, next, current); runs && changed {
			prior := old[current]
			rev.kept, rev.keptAt = &prior, at
		} else if !runs && rev.at != task.Place {
			rev.restarts = true
		}
	}
	return rev, true, nil, nil
}

// roleChanged is the index in next of the step pairs pair with old's index current, and whether
// next gives it another role (record.PlaceRole): the workflow core reads a report by the role of
// the step where the task stands, so that step keeps the role of the attempt that runs it.
func roleChanged(pairs []coreworkflow.PlanStepPair, old, next []record.PlanStep, current int) (int, bool) {
	for _, pair := range pairs {
		if pair.Previous == current && pair.Next >= 0 {
			return pair.Next, record.PlaceRole(record.PlaceStep, old[current]) != record.PlaceRole(record.PlaceStep, next[pair.Next])
		}
	}
	return -1, false
}

// endRemovedRuns ends, before the version is written, the attempt of each task that starts again
// on its new steps (revision.restarts), on the plan in force: an open run of the step is named
// stopped (nameEnd, stepStopped), and the agent that runs it is told once, by a message to its claim
// (record.RoleMessage), that the version removed the step and ended its attempt, with its session
// kept. Then the core settles the task's place as a stop's does (stoppedRunKey, settleStart), which
// ends that run and withdraws the start it still owes there, so a later report of the attempt is
// refused (the completion route's HANDOFF_STEP_REMOVED) and no start of the old position runs. The
// task starts at its new place once the version is written (startRevisedStep).
func (e *Engine) endRemovedRuns(ctx context.Context, tx pgx.Tx, fact intake.PlanGiven, given givenVersion) error {
	for _, id := range slices.Sorted(maps.Keys(given.revised)) {
		if !given.revised[id].restarts {
			continue
		}
		s, err := e.scopeOf(ctx, tx, *given.issue, id)
		if err != nil {
			return err
		}
		if s.walk.Place.Kind != record.PlaceStep || s.walk.State != record.TaskRunning {
			continue
		}
		place := s.walk.stepPlaceOf(s.walk.Place)
		run, ran, err := e.store.LatestRun(ctx, tx, s.issue.Key, place)
		if err != nil {
			return err
		}
		if step, inStep := standingStep(s); inStep {
			if err := e.nameEnd(ctx, s.issue, step, stepStopped); err != nil {
				return err
			}
		}
		if ran && run.Mark == record.RunOpen && run.Claim != "" {
			body := fmt.Sprintf("Version %d of the plan removed the %s step of task %s that you run, so your attempt at it has ended. Stop work on it: a report of it is refused.",
				fact.Plan.Version, run.Role, id)
			if err := e.enqueue(ctx, tx, s.issue.Key, record.RoleMessage{Role: string(run.Claim), Body: body}); err != nil {
				return err
			}
		}
		stopped := context.WithValue(ctx, stoppedRunKey{}, stoppedRun{issue: s.issue.Key, place: place})
		if err := e.settleStart(stopped, tx, s.issue.Key, id, s.walk.Place, 0, ""); err != nil {
			return err
		}
	}
	return nil
}

// moveRevised writes, once the version is written, the new position of the step each revised task
// stands at where the version moved it (revision.at), changing nothing else of the task: it is the
// same step (record.Store.RenumberTask). A task whose running step the
// version restarts moves when it starts there (startRevisedStep).
func (e *Engine) moveRevised(ctx context.Context, tx pgx.Tx, given givenVersion) error {
	for _, id := range slices.Sorted(maps.Keys(given.revised)) {
		rev := given.revised[id]
		task, ok := given.stored.TaskOf(id)
		if !ok || rev.restarts || rev.at == task.Place || task.Place.Kind != record.PlaceStep {
			continue
		}
		if err := e.store.RenumberTask(ctx, tx, task.ID, rev.at.Position); err != nil {
			return err
		}
	}
	return nil
}

// startRevisedStep starts each task that starts again on its new steps (revision.restarts) at its
// new place (revision.at): the next new step after the one the version removed, the step whose
// owed start the version moved, or, for a passed task, the first step the version added after its
// last. It runs there and that step's role starts on the task's own
// branch (start), with the version as its reason, and the task keeps its counts and its branch. A
// need the version added does not hold this start back, as it holds back no later step of a
// running task. It writes the move itself rather than through arrive, which would name the end
// of the step the task's old position names on the new steps; the attempt there ended before the
// version was written (endRemovedRuns).
func (e *Engine) startRevisedStep(ctx context.Context, tx pgx.Tx, fact intake.PlanGiven, given givenVersion) error {
	for _, id := range slices.Sorted(maps.Keys(given.revised)) {
		rev := given.revised[id]
		if !rev.restarts {
			continue
		}
		now, err := e.store.Issue(ctx, tx, given.issue.Key)
		if err != nil {
			return err
		}
		s, err := e.scopeOf(ctx, tx, *now, id)
		if err != nil {
			return err
		}
		reason := fmt.Sprintf("version %d of the plan changed the step task %s stood at", fact.Plan.Version, id)
		steps := s.walk.steps()
		if rev.at.Position < 1 || rev.at.Position > len(steps) {
			return fmt.Errorf("start the revised step of task %s of %s: its line %v holds no step %d", id, now.Key, s.walk.Line, rev.at.Position)
		}
		to := steps[rev.at.Position-1]
		pull, err := e.startPull(ctx, tx, s, taskPull{})
		if err != nil {
			return err
		}
		if status := PhaseStatus(to); status != s.issue.DispatchStatus {
			if err := e.enqueue(ctx, tx, s.issue.Key, record.OrdinaryStatusWrite(status, s.issue.DispatchStatus, "")); err != nil {
				return err
			}
			s.issue.Status = status
		}
		if err := e.moveTask(ctx, tx, &s, to, rev.at, record.TaskRunning); err != nil {
			return err
		}
		if _, err := e.putScope(ctx, tx, &s); err != nil {
			return err
		}
		if err := e.store.MarkIssueMoved(ctx, tx, s.issue.Key, e.now()); err != nil {
			return err
		}
		e.logOnCommit(ctx, "workflow: a revised task starts the step after its removed one", "issue", s.issue.Key, "tree", s.issue.Tree, "task", id,
			"place", placeWords(rev.at), "to", to, "reason", reason)
		role := s.walk.endingRole(to)
		if err := e.clearHandoff(ctx, tx, s.issue, s.walk, role); err != nil {
			return err
		}
		begun := record.WaitedStart{StartReason: reason, StartPull: pull.snapshot(), StepWaitFrom: to}
		if err := e.start(ctx, tx, s, role, begun, pull); err != nil {
			return err
		}
		if err := e.queueMovedNews(ctx, tx, s.issue); err != nil {
			return err
		}
	}
	return nil
}

// markNewNeeds marks each task of the plan in force that runs or is held and that fact's version
// gives a need it did not have (record.Store.MarkJoinsNeeds): newly required inputs gate the later
// work that uses them, so its next step's start waits for that need and goes through the join of
// its needs (StartStep). The step it stands at goes on.
func (e *Engine) markNewNeeds(ctx context.Context, tx pgx.Tx, fact intake.PlanGiven, given givenVersion) error {
	if given.stored == nil {
		return nil
	}
	for _, task := range given.stored.Tasks {
		if !task.State.RunningOrHeld() {
			continue
		}
		at := slices.IndexFunc(fact.Plan.Tasks, func(next plan.Task) bool { return next.ID == task.Task })
		if at < 0 || !slices.ContainsFunc(fact.Plan.Tasks[at].Needs, func(need string) bool { return !slices.Contains(task.Needs, need) }) {
			continue
		}
		if err := e.store.MarkJoinsNeeds(ctx, tx, task.ID, true); err != nil {
			return err
		}
	}
	return nil
}

// joinHeldNeeds queues, once a task passed its steps (startReady), the join of the needs of each
// running task of stored whose next step waits for a need a later version gave it (joinNewNeeds,
// waitForJoin), whose needs are all done now, and whose join is not queued yet. The join takes a
// new attempt (record.Store.WaitForJoin), so the end of any join of an earlier attempt, one that
// ran before the need was done, starts nothing. The join's end starts that step (taskJoined).
func (e *Engine) joinHeldNeeds(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan) error {
	for _, row := range stored.Tasks {
		if !row.JoinsNeeds || row.State != record.TaskRunning || row.StepWait != record.StepWaitJoin || !needsDone(stored, row) {
			continue
		}
		queued, err := e.store.TaskJoinQueued(ctx, tx, issue.Key, issue.Generation, row.Task, row.JoinAttempt)
		if err != nil {
			return err
		}
		if queued {
			continue
		}
		attempt, err := e.store.WaitForJoin(ctx, tx, issue.Key, issue.Generation, row.Task, e.now())
		if err != nil {
			return err
		}
		if err := e.queueJoin(ctx, tx, issue, row.Task, attempt); err != nil {
			return err
		}
	}
	return nil
}

// queueJoin queues the join of the needs of task of stored, the task_branch row of attempt
// (record.TaskBranch), once: a join already queued for that attempt is not queued again.
func (e *Engine) queueJoin(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, attempt int) error {
	queued, err := e.store.TaskJoinQueued(ctx, tx, issue.Key, issue.Generation, task, attempt)
	if err != nil || queued {
		return err
	}
	return e.enqueue(ctx, tx, issue.Key, record.TaskBranch{Generation: issue.Generation, Task: task, Attempt: attempt})
}
