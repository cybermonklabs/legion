package record

import (
	"fmt"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

// ReportedPlace is the place of a task that the owner's report of step names (complete_step's
// step): the step at that place, from 1, and the retro for 0.
func ReportedPlace(step int) TaskPlace {
	if step == 0 {
		return TaskPlace{Kind: PlaceRetro}
	}
	return TaskPlace{Kind: PlaceStep, Position: step}
}

// UnstoredAcceptanceStep is the place, from 1, of the owner's acceptance on the line of a run with
// no plan rows: today's line, phase.Order, whose steps are the default steps of a project that names
// none (`planner implementer tester reviewer acceptance:owner`), so step 5. The owner-step notice of
// such a run names its acceptance there (the workflow's todaysWalk), and the owner's report of that
// acceptance names it so (OwnerStepRuns).
func UnstoredAcceptanceStep() int {
	return slices.Index(LineSteps(phase.Order), phase.Accepting) + 1
}

// PlacePhase is the phase an issue stands in while its task runs at place on steps: the phase the
// step's role runs as at a step (plan.RunsAs, the phase plan.Line gives the step), retro at the
// retro, merging at the merge and admitted at no act, where a task waits for its first step; ""
// for a step the task does not hold.
func PlacePhase(place TaskPlace, steps []PlanStep) phase.Phase {
	switch place.Kind {
	case PlaceStep:
		if place.Position >= 1 && place.Position <= len(steps) {
			return plan.RunsAs(steps[place.Position-1].Role)
		}
		return ""
	case PlaceRetro:
		return phase.Retro
	case PlaceMerge:
		return phase.Merging
	}
	return phase.Admitted
}

// RunsAt says whether a task in state, standing at place on steps, runs there now: it runs, and
// issue stands, unheld, in the phase of that place (PlacePhase). The owner's report of its own step
// reads it (OwnerStepRuns).
func RunsAt(issue Issue, state TaskState, place TaskPlace, steps []PlanStep) bool {
	return state == TaskRunning && issue.Phase == PlacePhase(place, steps)
}

// OwnerStepRuns says whether the owner's report of step (from 1, and 0 for the retro:
// ReportedPlace) of task on issue finds that step running with the owner as its agent. On plan rows
// (stored) the task stands at that place in state and runs there now (RunsAt), and the owner does
// the place (PlaceWorker). A run with no plan rows walks the default steps, whose one step of the
// owner's is its acceptance: the report names that step (UnstoredAcceptanceStep) while the issue
// stands, unheld, in accepting (Issue.OwnersPlace). The route complete_step and the workflow's check
// of the report under the fact's lock both read it (api's completeStep, workflow's
// ownerStepRefusal), and each refuses a report where it does not hold with OwnerStepNotRunning,
// whose arguments are these.
func OwnerStepRuns(issue Issue, task string, stored bool, state TaskState, step int, place TaskPlace, steps []PlanStep) bool {
	if !stored {
		return step == UnstoredAcceptanceStep() && issue.Phase == phase.Accepting && issue.OwnersPlace()
	}
	if place != ReportedPlace(step) || !RunsAt(issue, state, place, steps) {
		return false
	}
	worker, ok := PlaceWorker(task, place, steps)
	return ok && worker.Owner()
}

// OwnerStepNotRunning is the sentence of OWNER_STEP_NOT_RUNNING, the refusal of the owner's report
// of step (from 1, and 0 for the retro) of task on issue while the task, in state, stands at place
// on steps, its plan's rows (no rows where stored is false, an issue with no plan rows), where
// OwnerStepRuns does not hold. It names where the task stands and who works that place, so the
// owner reads which report, if any, is its own now; where the task stands at the step named and the
// owner does it, what keeps that step from running is the task's state or the issue's phase (a
// hold), and it names those. The route complete_step and the workflow's check of the owner's report
// both write it (api's completeStep, workflow's ownerStepRefusal), so the two say one sentence.
func OwnerStepNotRunning(issue Issue, task string, stored bool, state TaskState, step int, place TaskPlace, steps []PlanStep) string {
	named := ReportedPlace(step)
	key := issue.Key
	reported := fmt.Sprintf("%s of task %s of %s", PlaceWords(named), task, key)
	if !stored {
		acceptance := ReportedPlace(UnstoredAcceptanceStep())
		return fmt.Sprintf("%s is not a step of yours that runs now: %s runs with no plan rows, whose one step of yours is its acceptance, %s, "+
			"which runs while it stands in accepting, and it stands in %s. This report changed nothing.", reported, key, PlaceWords(acceptance), issue.Phase)
	}
	worker, ok := PlaceWorker(task, place, steps)
	switch {
	case !ok:
		return fmt.Sprintf("%s is not a step of yours that runs now: %s stands at %s, which no agent works. This report changed nothing.", reported, key, PlaceWords(place))
	case place == named && worker.Owner():
		return fmt.Sprintf("%s is not a step of yours that runs now: %s stands in %s, and its task %s is %s at %s, so that step does not run. This report changed nothing.",
			reported, key, issue.Phase, task, state, PlaceWords(place))
	}
	return fmt.Sprintf("%s is not a step of yours that runs now: %s stands at %s (%s), whose agent is %s. This report changed nothing.",
		reported, key, PlaceWords(place), worker.Role, agentWords(worker, steps))
}

// OwnersRunNotRunning is the sentence of OWNER_STEP_NOT_RUNNING for the owner's report of step
// whose run, the one the owner-step notice named (Notice.OwnerStep: task and count of starts), is
// not the run of that step that is open now: open names the run that is (its task and count of
// starts), and ok false where no run of the issue is open. A report read for a run that ended,
// delayed past it, or of a task stopped and replaced at the same place, is so refused, and the
// step's open run is left as it stands.
func OwnersRunNotRunning(key string, step int, task string, run int64, open StepEntry, ok bool) string {
	reported := fmt.Sprintf("%s of task %s of %s, run %d", PlaceWords(ReportedPlace(step)), task, key, run)
	if !ok {
		return fmt.Sprintf("%s is not a run of yours that runs now: no run of a step of %s is open. This report changed nothing.", reported, key)
	}
	return fmt.Sprintf("%s is not a run of yours that runs now: the run open now is run %d of %s of task %s. This report changed nothing.",
		reported, open.Starts, PlaceWords(TaskPlace{Kind: open.Place.Kind, Position: open.Place.Place}), open.Place.Task)
}

// NotTheOwner is the sentence of NOT_THE_OWNER, the refusal of a report of a step of key's task
// whose key is owner from by, a claim that is not the owner's, owner (OwnerClaim): the steps of the
// key owner are the issue's own architect's, and an architect above the issue, which sign_off and
// request_backward_move take in accepting, reports none of them. The route complete_step and the
// workflow's check of the report under the fact's lock both write it.
func NotTheOwner(key string, owner, by claim.Token) string {
	return fmt.Sprintf("the steps of the key owner of %s are its own architect's, %s, and this report is of %s. This report changed nothing.", key, owner, by)
}

// SignOffNotTheOwners is the sentence of SIGNOFF_NOT_THE_OWNERS, the refusal of a sign-off of
// issue in accepting where the acceptance its task stands at, place of task on steps, is not the
// owner's own step (Issue.OwnersPlace): a step `acceptance` with no key, whose agent, the fresh
// agent of acceptance, ends it by its own verdict. The workflow's signOff writes it.
func SignOffNotTheOwners(issue Issue, task string, place TaskPlace, steps []PlanStep) string {
	worker, _ := PlaceWorker(task, place, steps)
	return fmt.Sprintf("%s (%s) of task %s of %s is not a step of yours: its agent is %s, which ends it with its own verdict, and a sign-off takes only an acceptance whose agent is the owner. This sign-off changed nothing.",
		PlaceWords(place), worker.Role, task, issue.Key, agentWords(worker, steps))
}

// ReturnTarget is the step, from 1, that the failed step at position of a task on steps returns
// its work to when its report names none: the first step before it whose recorded type is
// implementation. ok is false where no step before it has that type, and for a position that is no
// step of steps: the work then returns nowhere. A step of a role the deployment defines may stand
// before its task's implementer, and a stored type that no plan gives may stand anywhere; each
// reaches that answer. The workflow's return of a failed step (Walk.returnTarget) and the owner's
// fail of its acceptance (api's ownersAcceptance) both read it.
func ReturnTarget(steps []PlanStep, position int) (int, bool) {
	if position < 1 || position > len(steps) {
		return 0, false
	}
	for i, step := range steps[:position-1] {
		if step.Type == plan.TypeImplementation {
			return i + 1, true
		}
	}
	return 0, false
}

// agentWords is the agent of worker, a place of a task whose rows are steps (PlaceWorker), as a
// sentence names it: `the owner` where the owner does the place, and its name (Worker.Name)
// otherwise.
func agentWords(worker Worker, steps []PlanStep) string {
	if worker.Owner() {
		return "the owner"
	}
	return string(worker.Name(steps))
}
