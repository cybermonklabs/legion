package workflow

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// compareVersion reads into given the plan in force at fact's generation and what fact's version
// changes over it (versionRefusal's second and third paragraphs), and answers the refusal that
// comparison makes, nil for none. Before the first step that will run the version, a version in
// force that only earlier owners gave is passed over (passedOver), and the version is judged as the
// first plan of that step: before the generation's first step, and for every plan waiting at
// generation 0, whose first step is the next one. Those owners are judged in the tree that step
// runs in: the giver's tree for a plan waiting for its release (givenVersion.released), the
// issue's own otherwise. A give of the version in force itself is taken (sameVersion), and compares
// nothing. A later version is compared with the plan in force only where the route read that
// version before the fact (intake.HeldPlan.Reads), and else refused (intake.HeldPlanChanged).
//
// Each implementation task has at least one step that attests its work, and compareVersion holds
// each version to it in the same three cases: a first plan is refused for each task no step attests
// (plan.Unattested); the version in force given again is taken, and each such task of it is kept
// as warned (plan.UnattestedKept); a later version is refused for each such task that is new or
// newly so, and each it leaves as the plan in force held it is kept as warned (plan.UnattestedSince,
// against heldPlan). Each version is judged at the steps the workflow runs: a step the workflow
// keeps (givenRows) at the type stored with it, which the engine judges it at
// (record.AttestingStep), and a step it writes at the type its role has now. The refused tasks are
// given.unattested, which versionRefusal logs where its answer is that refusal (refusedUnattested),
// and the warned ones given.warned, which planGiven logs once the version is taken
// (warnUnattested). A later version's reasons of attestation come after the comparison's other
// reasons, in one refusal.
//
// When both block IDs are known, plan.CompareTasks keeps the held ID for a run Dispatch dates
// from at or before the held version: Legion already took that run (plan.Task.Replaces). A later
// occurrence also keeps the held ID if record.PlanTask.CanRemoveFromPlan is false: a refused
// removal never took effect. givenRows writes the resulting IDs.
func (e *Engine) compareVersion(ctx context.Context, tx pgx.Tx, fact *intake.PlanGiven, given *givenVersion) (*intake.Refusal, error) {
	var err error
	if given.stored, err = e.store.Plan(ctx, tx, fact.Issue, fact.Generation); err != nil {
		return nil, err
	}
	if given.stored != nil && given.issue != nil && (!given.recorded || beforeItsWork(*given.issue)) {
		judged := *given.issue
		if given.released {
			judged.Tree = fact.Adopting
		}
		earlier, err := record.GivenByEarlierOwners(ctx, e.store, tx, given.stored.Version, judged)
		if err != nil {
			return nil, err
		}
		if earlier {
			given.passedOver, given.stored = &given.stored.Version, nil
		}
	}
	if given.stored == nil {
		if given.recorded && !beforeItsWork(*given.issue) {
			return intake.PlanRefused([]plan.Refusal{intake.StartedBeforePlans(given.issue.Key)}), nil
		}
		if given.unattested = plan.Unattested(fact.Plan, e.cfg.Deployment); len(given.unattested) > 0 {
			return intake.PlanRefused(given.unattested), nil
		}
		return nil, nil
	}
	if given.taken = sameVersion(given.stored.Version, fact.Plan); given.taken {
		given.warned = plan.UnattestedKept(fact.Plan, e.cfg.Deployment, given.stored.StepTypes())
		return nil, nil
	}
	if refusal := laterVersionRefusal(fact.Issue, given.stored.Version, fact.Plan); refusal != nil {
		return refusal, nil
	}
	if given.unread = !fact.Held.Reads(given.stored.Version); given.unread {
		return intake.PlanRefused([]plan.Refusal{intake.HeldPlanChanged(fact.Issue, fact.Held, given.stored.Version)}), nil
	}
	held := heldPlan(given.stored, fact.Held)
	fact.Plan, given.taskDiff = plan.CompareTasks(held, fact.Plan, func(id string) bool {
		task, ok := given.stored.TaskOf(id)
		return ok && !task.CanRemoveFromPlan()
	})
	var running []plan.Refusal
	for _, id := range given.taskDiff.Changed {
		task, ok := given.stored.TaskOf(id)
		removing := given.taskDiff.Removes(id)
		if !ok || (removing && task.CanRemoveFromPlan()) {
			given.changed = append(given.changed, id)
			continue
		}
		state := task.State
		if refusal := intake.FinishedTask(fact.Issue, id, state, intake.ChangeOfTask); refusal != nil {
			return refusal, nil
		}
		if removing {
			running = append(running, plan.RunningTaskChanged(id))
			continue
		}
		// A held task is read as a running one (record.TaskState.RunningOrHeld): it stands at its
		// place, as a running task of a held issue does.
		if !state.RunningOrHeld() && state != record.TaskPassed {
			given.changed = append(given.changed, id)
			continue
		}
		if refusal := plan.RunningChange(held, fact.Plan, id); refusal != nil && !e.definesRefusedRole(*fact, given.stored, task, held) {
			running = append(running, *refusal)
			continue
		}
		given.textOnly = append(given.textOnly, id)
	}
	// The version keeps the stored steps of each task it leaves as it was and of each running task
	// it changes in its text alone (givenRows), so each of those steps is judged at its stored type.
	stored := given.stored.StepTypes()
	kept := plan.StepTypes{}
	for task, types := range stored {
		if _, found := slices.BinarySearch(given.taskDiff.Changed, task); !found || slices.Contains(given.textOnly, task) {
			kept[task] = types
		}
	}
	unattested, warned := plan.UnattestedSince(fact.Plan, held, e.cfg.Deployment, stored, kept)
	given.warned = warned
	if given.issue != nil {
		moved, err := e.startedTasksMoved(*given.issue, *fact, *given, running)
		if err != nil {
			return nil, err
		}
		running = append(running, moved...)
	}
	if running = append(running, unattested...); len(running) > 0 {
		given.unattested = unattested
		return intake.PlanRefused(running), nil
	}
	return nil, nil
}

// definesRefusedRole says whether fact's version changes task, a task of stored that runs, in
// nothing but the definition of the role of the step it stands at, where the engine refused that
// step's start because the deployment no longer lists its model (Walk.lostWork, refuseLostStart).
// No agent works that step, so a version that keeps its role and replaces the unavailable model
// is taken. It starts on the original obligation once the version is written (CoreEvents.HandBack).
// Compare the rest of the plan with the current role definition restored: an owed start names
// its role, so this exception must not allow the version to change the step's role.
func (e *Engine) definesRefusedRole(fact intake.PlanGiven, stored *record.StoredPlan, task record.PlanTask, held plan.Plan) bool {
	if task.State != record.TaskRunning {
		return false
	}
	w := walkOfTask(fact.Issue, stored, task)
	_, role, lost := w.lostWork(w.Place, e.cfg.Deployment)
	if !lost {
		return false
	}
	w.Roles = roleRows(fact)
	if _, _, still := w.lostWork(w.Place, e.cfg.Deployment); still {
		return false
	}
	named := func(r plan.PlanRole) bool { return r.Name == role }
	kept := fact.Plan
	kept.Roles = slices.DeleteFunc(slices.Clone(fact.Plan.Roles), named)
	if i := slices.IndexFunc(held.Roles, named); i >= 0 {
		kept.Roles = append(kept.Roles, held.Roles[i])
	}
	return plan.RunningChange(held, kept, task.Task) == nil
}

// startedTasksMoved is the refusal of the version for each task of the plan in force that runs or
// is held, read as a running task as compareVersion reads it, and that no reason in refused names
// already, so no task is named twice: a task whose pull request base the version would move
// (record.StoredPlan.BaseOf) while whether it merges by itself stays (record.StoredPlan.MergesTask),
// and else a task whose step at its place the version would run as another agent. A version that
// changes whether a started task merges is taken, and the task keeps the base its pull request
// records. It compares the version as givenRows would write it, without writing it, and keeps the
// branch of each task the generation already knows.
//
// A changed task count cannot change a stored run's worker. Compare the stored logical step
// names directly, beside the pull request base, without deriving a worker from the task count.
func (e *Engine) startedTasksMoved(issue record.Issue, fact intake.PlanGiven, given givenVersion, refused []plan.Refusal) ([]plan.Refusal, error) {
	var started []record.PlanTask
	for _, task := range given.stored.Tasks {
		if (task.State.RunningOrHeld() || task.State == record.TaskPassed) && !slices.ContainsFunc(refused, func(r plan.Refusal) bool { return r.Task == task.Task }) {
			started = append(started, task)
		}
	}
	if len(started) == 0 {
		return nil, nil
	}
	_, tasks, steps := givenRows(fact, given, e.cfg.DefaultSteps, e.cfg.Deployment, e.now())
	next := record.StoredPlan{Tasks: tasks, Steps: make(map[string][]record.PlanStep, len(tasks))}
	for i, task := range next.Tasks {
		if before, ok := given.stored.TaskOf(task.Task); ok {
			next.Tasks[i].Branch = before.Branch
		}
	}
	for _, step := range steps {
		next.Steps[step.Task] = append(next.Steps[step.Task], step)
	}
	var reasons []plan.Refusal
	for _, task := range started {
		before, err := given.stored.BaseOf(issue, task.Task)
		if err != nil {
			return nil, err
		}
		after, err := next.BaseOf(issue, task.Task)
		if err != nil {
			return nil, err
		}
		if before != after && given.stored.MergesTask(task.Task) == next.MergesTask(task.Task) {
			reasons = append(reasons, plan.Refusal{Task: task.Task, Reason: fmt.Sprintf(
				"task %s has started on the base %s, and this version would base it on %s: stop it with stop_task before you change its base.",
				task.Task, before, after)})
			continue
		}
		from, _ := record.StepOfPlace(given.stored.Steps[task.Task], task.Place)
		to, _ := record.StepOfPlace(next.Steps[task.Task], task.Place)
		if from.Agent != to.Agent {
			reasons = append(reasons, plan.Refusal{Task: task.Task, Reason: fmt.Sprintf(
				"task %s runs its %s as the agent %s, and this version would run it as the agent %s: stop it with stop_task before you change which agent runs it.",
				task.Task, placeWords(task.Place), from.Agent, to.Agent)})
		}
	}
	return reasons, nil
}

// sameVersion says whether next is held, the version in force, as an owner gave it: a version of
// the same document, at the same number. Every version an owner gave names its document: an
// owner's (record.PlanSourceOwner), and a version of the default steps whose text an owner changed
// (versionRefusal), which keeps the source default. Version 0 of the default steps names none, so
// no give is it. A give of held is no later version: it is the version that runs or that the first
// step will run, and versionRefusal answers it taken, but an owner's version of an issue whose
// group runs the project's default steps (retakesDefault).
func sameVersion(held record.PlanVersion, next plan.Plan) bool {
	return held.ArtifactID != "" && held.ArtifactID == next.ArtifactID && held.Version == next.Version
}

// laterVersionRefusal is the refusal of next, given for issue over held, the version in force:
// a version of another document than the one held was read from (PlanDocumentChanged), but over
// version 0 of the project's default steps, which no document wrote, and a version at or below
// held (PlanVersionOld), which versionRefusal asks only of a version that is not held itself
// (sameVersion). nil for a later version of the same document. A version of the default steps
// that an owner changed the text of default in (versionRefusal) keeps the source default and
// names its document, so the owner's later versions are of that document too.
func laterVersionRefusal(issue string, held record.PlanVersion, next plan.Plan) *intake.Refusal {
	if held.ArtifactID != "" && next.ArtifactID != held.ArtifactID {
		return intake.PlanDocumentChanged(issue, held.ArtifactID)
	}
	if next.Version <= held.Version {
		return intake.PlanVersionOld(issue, held.Version, next.Version)
	}
	return nil
}

// heldPlan is the plan in force of stored as its owner's blocks gave it, which a later version is
// compared with (plan.CompareTasks): each task's block as its row stores it (record.PlanTask.Block),
// with the part, the parent and the owner read, the task of read of its id (intake.HeldPlan, the
// version the route read from its document before the fact, which compareVersion holds to be the
// version of stored), and the steps it names. A task read holds none of has no part, no parent and
// no owner, as a task of version 0 of the default steps has. Its steps are its stored steps, but
// for a block that named none (record.PlanTask.StepsByDefault), whose stored steps are the default
// steps it runs, which a block naming them would differ from.
func heldPlan(stored *record.StoredPlan, read intake.HeldPlan) plan.Plan {
	held := plan.Plan{ArtifactID: stored.Version.ArtifactID, Version: stored.Version.Version}
	for i := range stored.Tasks {
		task := &stored.Tasks[i]
		block := task.Block()
		if stored.Version.Source == record.PlanSourceDefault {
			block.BlockID = ""
		}
		if readBlock, ok := read.TaskOf(task.Task); ok {
			block.PartOf, block.ParentRef, block.Owner = readBlock.PartOf, readBlock.ParentRef, readBlock.Owner
			if stored.Version.Source == record.PlanSourceOwner && block.BlockID == "" {
				block.BlockID = readBlock.BlockID
			}
		}
		if !task.StepsByDefault {
			block.Steps = record.NamedSteps(stored.Steps[task.Task])
		}
		held.Tasks = append(held.Tasks, block)
	}
	held.Roles = record.PlanRoles(stored.Roles)
	return held
}
