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
// them, and whether the version removes the step the task runs, whose open run then ends and whose
// task starts at that place (endRemovedRun, startRevisedStep).
type revision struct {
	places  []int
	at      record.TaskPlace
	removed bool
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
	started := map[int]bool{}
	for _, run := range runs {
		if run.Ref.Task().String() != task.Task || run.Ref.Kind() != record.PlaceStep {
			continue
		}
		top = max(top, run.Ref.Position())
		if run.Ref.Task() == task.ID {
			started[run.Ref.Position()] = true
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
	for _, pair := range coreworkflow.AlignPlanSteps(from, to) {
		switch {
		case pair.Next < 0:
			if current >= 0 && pair.Previous == current {
				pending, rev.removed = true, running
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
	return rev, true, nil, nil
}

// endRemovedRuns ends, before the version is written, the open run of each task whose running step
// the version removes (revision.removed): the end is named stopped (nameEnd, stepStopped), the
// agent that runs it is told once that the version removed the step and ended its attempt, by a
// message to its claim (record.RoleMessage), with its session kept, and the run ends on the plan in
// force (endStoppedRun), so a later report of it is refused. The task starts at its new place once
// the version is written (startRevisedStep).
func (e *Engine) endRemovedRuns(ctx context.Context, tx pgx.Tx, fact intake.PlanGiven, given givenVersion) error {
	for _, id := range slices.Sorted(maps.Keys(given.revised)) {
		if !given.revised[id].removed {
			continue
		}
		s, err := e.scopeOf(ctx, tx, *given.issue, id)
		if err != nil {
			return err
		}
		step, inStep := standingStep(s)
		if !inStep {
			continue
		}
		run, ran, err := e.store.LatestRun(ctx, tx, s.issue.Key, step.place)
		if err != nil {
			return err
		}
		if err := e.nameEnd(ctx, s.issue, step, stepStopped); err != nil {
			return err
		}
		if ran && run.Mark == record.RunOpen && run.Claim != "" {
			body := fmt.Sprintf("Version %d of the plan removed the %s step of task %s that you run, so your attempt at it has ended. Stop work on it: a report of it is refused.",
				fact.Plan.Version, step.role, id)
			if err := e.enqueue(ctx, tx, s.issue.Key, record.RoleMessage{Role: string(run.Claim), Body: body}); err != nil {
				return err
			}
		}
		if err := e.endStoppedRun(ctx, tx, s, step); err != nil {
			return err
		}
	}
	return nil
}

// moveRevised writes, once the version is written, the new position of the step each revised task
// stands at where the version moved it (revision.at), changing nothing else of the task: it is the
// same step (record.Store.RenumberTask). A task whose running step the
// version removed moves when it starts there (startRevisedStep).
func (e *Engine) moveRevised(ctx context.Context, tx pgx.Tx, given givenVersion) error {
	for _, id := range slices.Sorted(maps.Keys(given.revised)) {
		rev := given.revised[id]
		task, ok := given.stored.TaskOf(id)
		if !ok || rev.removed || rev.at == task.Place || task.Place.Kind != record.PlaceStep {
			continue
		}
		if err := e.store.RenumberTask(ctx, tx, task.ID, rev.at.Position); err != nil {
			return err
		}
	}
	return nil
}

// startRevisedStep starts each task whose running step the version removed at its new place
// (revision.at), the next new step after the removed one, as a task moves into a step: where a task
// it needs is not done it waits for it (waitAtNoAct), and else it runs there and that step's role
// starts on the task's own branch (start), with the version as its reason. The open run of the
// removed step ended before the version was written (endRemovedRuns).
func (e *Engine) startRevisedStep(ctx context.Context, tx pgx.Tx, fact intake.PlanGiven, given givenVersion) error {
	for _, id := range slices.Sorted(maps.Keys(given.revised)) {
		rev := given.revised[id]
		if !rev.removed {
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
		row, ok := s.plan.TaskOf(id)
		if !ok {
			return fmt.Errorf("start the revised step of task %s of %s: its plan holds no such task", id, now.Key)
		}
		reason := fmt.Sprintf("version %d of the plan removed the step task %s ran", fact.Plan.Version, id)
		if !needsDone(s.plan, row) {
			if _, err := e.waitAtNoAct(ctx, tx, &s, reason); err != nil {
				return err
			}
			continue
		}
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
