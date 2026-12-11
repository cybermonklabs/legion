package record

import (
	"fmt"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

// OwnerStepRuns says whether the owner's report of step reported (from 1, and 0 for the retro:
// ReportedPlace) of task on issue finds that step running with the owner as its agent, and where it
// does not, the sentence of OWNER_STEP_NOT_RUNNING that refuses the report. It reads the selected
// task's own standing, never another task's phase. On plan rows (stored) the task stands at that
// place in state, runs there, the owner does the place (OwnerWorksPlace), and the issue stands,
// unheld, in the phase of that place on the task's line (PhaseAt). A run with no plan rows walks
// the default steps, whose one step of the owner's is its acceptance: the report names that step
// while the issue stands, unheld, in accepting. The route complete_step and the workflow's check of
// the report under the fact's lock share this eligibility rule. Each separately fences the actual
// stored run and supplies its current-run diagnostic through OwnerRunNotRunning.
func OwnerStepRuns(issue Issue, task string, stored bool, state TaskState, reported int, place TaskPlace, steps []PlanStep) (string, bool) {
	named := ReportedPlace(reported)
	if issue.Hold == nil {
		if !stored {
			acceptance, ok := PlaceOn(phase.Order, phase.Accepting)
			if ok && issue.Phase == phase.Accepting && named == acceptance {
				return "", true
			}
		} else if state == TaskRunning && named == place && OwnerWorksPlace(steps, place) && issue.Phase == PhaseAt(Line(steps, true), place, TaskRunning) {
			return "", true
		}
	}
	return fmt.Sprintf("the reported step %d of task %s of %s is not your running step; nothing was recorded", reported, task, issue.Key), false
}

// OwnerRunNotRunning identifies the rejected report and, when supplied and different, the owner's
// actual open run from the caller's snapshot. It grants no authority and changes no selection.
func OwnerRunNotRunning(issue, task string, step int, starts int64, current *Run) string {
	message := fmt.Sprintf("step %d of task %s of %s at run %d is not your open step.", step, task, issue, starts)
	if current != nil && (current.Ref.Issue() != issue || current.Ref.Task().String() != task ||
		current.Ref.Position() != step || current.Ref.Starts() != starts) {
		message += fmt.Sprintf(" Your open run is step %d of task %s at run %d, generation %d.",
			current.Ref.Position(), current.Ref.Task(), current.Ref.Starts(), current.Ref.Generation())
	}
	return message + " Nothing was recorded."
}

// ReturnTarget is the step, from 1, that the failed step at position of a task on steps returns
// its work to when its report names none: the first step before it whose recorded type is
// implementation. ok is false where no step before it has that type, and for a position that is no
// step of steps: the work then returns nowhere. A step of a role the deployment defines may stand
// before its task's implementer, and a stored type that no plan gives may stand anywhere; each
// reaches that answer, since the type decides and the role's spelling none of it. The workflow's
// return of a failed step (Walk.returnTarget) and the owner's fail of its acceptance (api's
// completeStep) both read it.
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

// ActiveInWorkflow says whether the issue is in the workflow and held by nothing, where its roles
// act on its task: the issue's half of whether a merge forward asked of the owner is open
// (OwnerActsForMerge).
func (i Issue) ActiveInWorkflow() bool {
	return i.Hold == nil && InWorkflow(i)
}

// OwnerActsForMerge says whether the record holds a merge forward of pr, the pull request of
// issue, asked of owner, issue's owner (OwnerClaim), that has not ended: an act as the
// implementer, for which the owner's slot holds the implement App (the daemon's ActsAs). The ask
// is the owner's where the claim it reached (MergeForward.Agent, the agent of the task's
// implementation step) is the owner's, whatever that step's role is called; an ask of another
// agent leaves the owner's slot alone. It has not ended while the issue is in the workflow and held
// by nothing (Issue.ActiveInWorkflow) and pr holds the ask owed where the issue stands
// (OwedMergeForward). Each other state of the two records is an end of it: the landing; the
// withdrawal of the ask; the clear of the ask on a move into the implementation step, a new
// generation of the issue or its leave; the close or the merge of the pull request; a hold, a
// stopped task's among them; and the issue's leave. It is the one predicate of the question: the
// workflow asks it before and after each write of either record, queuing the write-back of the
// owner's slot where the write ends the ask (workflow's ownerMergeWritten and
// ownerMergeIssueWritten) and asking the owner again where a write of the issue opens it again
// (workflow's askOwnerAgain), and the daemon's ActsAs asks it at each write of the owner's slot.
func OwnerActsForMerge(issue Issue, pr *PullRequest, owner claim.Token) bool {
	if pr == nil || !issue.ActiveInWorkflow() {
		return false
	}
	asked, owed := OwedMergeForward(*pr, issue, StandsAt(issue))
	return owed && asked.Agent == owner
}

// OwnerActOfRun is the role whose App the slot of owner, issue's owner, holds for run, an open run
// of the owner's claim as the architect, and whether that run is an act of the owner at all, read
// from the role and type the run's start kept (Run.Kept), never from the role a later plan gives
// that place; the caller judges whether that role's App is the owner's own. A step is an act while
// the issue is in the workflow, held by nothing,
// at the run's generation, and stored's task of the run runs at the run's place. A retro is an act
// where it is the owner's: the retro of the issue's own run while it stands in retro, or the retro
// after a close the record holds open with the owner as its agent (retro), at the generation that
// owes it, whatever later plan or close came since; its type is the implementation, and a retro of a
// plan with no implementation step is no act. A role a plan defines is read by its type: an
// implementation as the implementer, any other as the architect. An upgraded start that kept no
// work role reads it from the plan of its own generation.
func OwnerActOfRun(issue Issue, owner claim.Token, run Run, stored *StoredPlan, retro *RunRetro) (claim.Role, bool) {
	if run.Claim != owner || run.Role != claim.RoleArchitect {
		return "", false
	}
	sequentialRetro := retro == nil && issue.Phase == phase.Retro && issue.ActiveInWorkflow() && run.Ref.Kind() == PlaceRetro && run.Ref.Generation() == issue.Generation
	isRetro := sequentialRetro || retro != nil && retro.Agent == owner && run.Ref.Kind() == PlaceRetro && run.Ref.Generation() == retro.Generation
	if !isRetro {
		if !issue.ActiveInWorkflow() || run.Ref.Generation() != issue.Generation || run.Ref.Kind() != PlaceStep || stored == nil {
			return "", false
		}
		task, ok := stored.TaskOf(run.Ref.Task().String())
		if !ok || task.ID != run.Ref.Task() || task.State != TaskRunning || task.Place != run.Ref.Place().TaskPlace() {
			return "", false
		}
	}
	role, typ := claim.Role(run.Kept.Role), plan.Type(run.Kept.Type)
	if stored != nil {
		steps := stored.Steps[run.Ref.Task().String()]
		if isRetro {
			step, implementation := StepOfPlace(steps, TaskPlace{Kind: PlaceRetro})
			if !implementation {
				return "", false
			}
			role, typ = claim.Role(step.Role), plan.TypeImplementation
		} else if role == "" {
			step, _ := StepAt(steps, run.Ref.Place().TaskPlace())
			role, typ = claim.Role(step.Role), step.Type
		}
	}
	if stored != nil && !plan.IsLegionName(string(role)) && slices.ContainsFunc(stored.Roles, func(d PlanRole) bool { return d.Role == string(role) }) {
		role = claim.RoleArchitect
		if typ == plan.TypeImplementation {
			role = claim.RoleImplementer
		}
	}
	if role == "" {
		role = claim.RoleArchitect
	}
	return role, true
}
