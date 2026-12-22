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
// force that only earlier owners gave is passed over. The first plan may not leave out a task
// with work that the first step would otherwise carry. A plan waiting at generation 0 is judged
// for the run that will take it, in the giver's tree if the plan waits for a release. Later
// versions are judged against the same version the route read.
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
// (warnUnattested). A version's reasons of attestation come after the comparison's other reasons:
// a first plan that leaves out work is refused for that work alone, and a later version's reasons
// of attestation follow its other reasons in one refusal.
//
// A version removes a task where it leaves the task's slug out and where it gives the slug to a new
// block (plan.TaskChanges.Removes), and removalRefusal decides both alike. When both block IDs are
// known, plan.CompareTasks keeps the held ID for a run Dispatch dates from at or before the held
// version: Legion already took that run (plan.Task.Replaces). A later occurrence also keeps the
// held ID where removalRefusal would refuse the held task's removal: a refused removal never took
// effect. givenRows writes the resulting IDs.
func (e *Engine) compareVersion(ctx context.Context, tx pgx.Tx, fact *intake.PlanGiven, given *givenVersion) (*intake.Refusal, error) {
	var err error
	var work issueWork
	if given.stored, err = e.store.Plan(ctx, tx, fact.Issue, fact.Generation); err != nil {
		return nil, err
	}
	judged := given.issue
	if given.released {
		released := *judged
		released.Tree, released.Managing, released.ManagedAway = fact.Adopting, "", false
		judged = &released
	}
	if given.stored != nil && judged != nil && (!given.recorded || beforeItsWork(*judged)) {
		earlier, err := record.GivenByEarlierOwners(ctx, e.store, tx, given.stored.Version, *judged)
		if err != nil {
			return nil, err
		}
		if earlier && given.recorded {
			choice, err := e.selectFirstPlan(ctx, tx, judged, false, &work)
			if err != nil {
				return nil, err
			}
			if len(choice.kept) != 0 && choice.plan.Version.Generation == given.stored.Version.Generation {
				earlier = false
			}
		}
		if earlier {
			given.passedOver, given.stored = &given.stored.Version, nil
		}
	}
	if given.stored == nil {
		if judged != nil {
			if given.recorded && !beforeItsWork(*judged) {
				return intake.PlanRefused([]plan.Refusal{intake.StartedBeforePlans(judged.Key)}), nil
			}
			if refusal, err := e.firstPlanRefusal(ctx, tx, fact, judged, &work); err != nil || refusal != nil {
				return refusal, err
			}
		}
		if given.unattested = plan.Unattested(fact.Plan, e.cfg.Deployment); len(given.unattested) > 0 {
			return intake.PlanRefused(given.unattested), nil
		}
		return nil, nil
	}
	if given.taken = sameVersion(given.stored.Version, fact.Plan); given.taken {
		given.warned = plan.UnattestedKept(fact.Plan, e.cfg.Deployment, given.stored.StepTypes())
		// Another giver moves a pending version's given_at forward. That can select it over a
		// later run's plan, unlike an unchanged replay by one of the version's existing givers.
		if !given.recorded && judged != nil && !slices.Contains(given.stored.Version.Givers(), fact.GivenBy) {
			return e.firstPlanRefusal(ctx, tx, fact, judged, &work)
		}
		return nil, nil
	}
	if refusal := laterVersionRefusal(fact.Issue, given.stored.Version, fact.Plan); refusal != nil {
		return refusal, nil
	}
	if given.unread = !fact.Held.Reads(given.stored.Version); given.unread {
		return intake.PlanRefused([]plan.Refusal{intake.HeldPlanChanged(fact.Issue, fact.Held, given.stored.Version)}), nil
	}
	if !given.recorded && judged != nil {
		if refusal, err := e.firstPlanRefusal(ctx, tx, fact, judged, &work); err != nil || refusal != nil {
			return refusal, err
		}
	}
	held := heldPlan(given.stored, fact.Held)
	var keepErr error
	fact.Plan, given.taskDiff = plan.CompareTasks(held, fact.Plan, func(id string) bool {
		task, ok := given.stored.TaskOf(id)
		if !ok || keepErr != nil {
			return false
		}
		finished, reason, err := e.removalRefusal(ctx, tx, judged, fact, task, &work)
		keepErr = err
		return finished != nil || reason.Reason != ""
	})
	if keepErr != nil {
		return nil, keepErr
	}
	var refused []plan.Refusal
	for _, id := range given.taskDiff.Changed {
		task, ok := given.stored.TaskOf(id)
		if !ok {
			given.changed = append(given.changed, id)
			continue
		}
		if given.taskDiff.Removes(id) {
			finished, reason, err := e.removalRefusal(ctx, tx, judged, fact, task, &work)
			if err != nil {
				return nil, err
			}
			if finished != nil {
				return finished, nil
			}
			if reason.Reason != "" {
				refused = append(refused, reason)
			} else {
				given.changed = append(given.changed, id)
			}
			continue
		}
		state := task.State
		if refusal := intake.FinishedTask(fact.Issue, id, state, intake.ChangeOfTask); refusal != nil {
			return refusal, nil
		}
		// A held task is read as a running one (record.TaskState.RunningOrHeld): it stands at its
		// place, as a running task of a held issue does.
		if !state.RunningOrHeld() && state != record.TaskPassed {
			given.changed = append(given.changed, id)
			continue
		}
		if refusal := plan.RunningChange(held, fact.Plan, id); refusal != nil && !e.definesRefusedRole(*fact, given.stored, task, held) {
			refused = append(refused, *refusal)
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
	refused = append(refused, mergeMovedFromRunning(given.stored, fact.Plan, refused)...)
	refused = append(refused, mergeMovedToPassed(given.stored, fact.Plan, refused)...)
	if given.issue != nil {
		moved, err := e.startedTasksMoved(*given.issue, *fact, *given, refused)
		if err != nil {
			return nil, err
		}
		refused = append(refused, moved...)
	}
	if refused = append(refused, unattested...); len(refused) > 0 {
		given.unattested = unattested
		return intake.PlanRefused(refused), nil
	}
	return nil, nil
}

// mergeMovedFromRunning is the refusal of next where it moves the merge away from the task of
// stored that merges (record.StoredPlan.MergingTask, the one task no task needs) while that task
// runs or is held, read as a running task as compareVersion reads it: next keeps that task and
// makes another task need it, so it would merge no more (intake.MergeMovedFromRunningTask). That
// task started as the task that merges: its line ends at its retro and its merge (plan.Line,
// Walk.Merges), and its pull request is the issue's merge (record.Store.MergePullRequest), on the
// issue's own branch where it needs no task and on its own task branch where it needs others
// (record.Store.AssignTaskBranch); the version would end its line at its last step
// and give the merge to a task that started on none of that. A task that waits, and a stopped
// task that starts again, start on whatever the plan in force gives them then (startReady,
// startAtFirstStep), so a version that moves the merge away from one of those is taken. None where
// refused, the reasons compareVersion gives already, names that task (a change of it beyond its
// text, plan.RunningChange), so no task is named twice.
func mergeMovedFromRunning(stored *record.StoredPlan, next plan.Plan, refused []plan.Refusal) []plan.Refusal {
	merging, ok := stored.MergingTask()
	if !ok || slices.ContainsFunc(refused, func(reason plan.Refusal) bool { return reason.Task == merging }) {
		return nil
	}
	if task, _ := stored.TaskOf(merging); !task.State.RunningOrHeld() && task.State != record.TaskPassed {
		return nil
	}
	var needers []string
	for _, task := range next.Tasks {
		if slices.Contains(task.Needs, merging) {
			needers = append(needers, task.ID)
		}
	}
	if len(needers) == 0 {
		return nil
	}
	slices.Sort(needers)
	return []plan.Refusal{intake.MergeMovedFromRunningTask(merging, needers)}
}

// mergeMovedToPassed is the refusal of next where it makes a task of stored whose own steps passed
// (record.TaskState.StepsPassed: passed, waiting for its attestation, or done) and that does not
// merge now (record.StoredPlan.MergingTask) the task that merges: next leaves no task needing it,
// so it is the one task no task needs (plan.Sinks). Its line ended at its last step, which it
// passed, and no move takes such a task to a merge, and the issue's phase passes over it
// (tasksPhaseBesides), so the issue would reach done with its work never merged. A running or held
// task takes the merge, since its walk reads the plan in force and goes on to the retro and the
// merge after its last step. None where refused, the reasons compareVersion gives already, names
// that task, so no task is named twice.
func mergeMovedToPassed(stored *record.StoredPlan, next plan.Plan, refused []plan.Refusal) []plan.Refusal {
	sinks := plan.Sinks(next.Tasks)
	if len(sinks) != 1 || slices.ContainsFunc(refused, func(reason plan.Refusal) bool { return reason.Task == sinks[0] }) {
		return nil
	}
	if merging, ok := stored.MergingTask(); ok && merging == sinks[0] {
		return nil
	}
	if task, ok := stored.TaskOf(sinks[0]); !ok || !task.State.StepsPassed() {
		return nil
	}
	return []plan.Refusal{intake.MergeMovedToPassedTask(sinks[0])}
}

// definesRefusedRole says whether fact's version changes task, a task of stored that runs, in
// nothing but the definition of the role of the step it stands at, where the engine refused that
// step's start because the deployment no longer defines the role or lists its model
// (Walk.lostWork, refuseLostStart), and the version's definition lets the step start: no agent
// works that step, so the version that defines its role under the same name is taken, and the
// start the core owes starts once the version is written (afterVersion, CoreEvents.HandBack). The
// definition is compared with the one held, the plan in force, gives the role, or none
// (plan.RunningChange of the version with held's definition of the role). A version that runs the
// step as another role still changes the running task beyond its text and is refused, since the
// start the core owes names the role, and so is one whose definition leaves the step lost.
func (e *Engine) definesRefusedRole(fact intake.PlanGiven, stored *record.StoredPlan, task record.PlanTask, held plan.Plan) bool {
	if task.State != record.TaskRunning {
		return false
	}
	merging, _ := stored.MergingTask()
	w := walkOfTask(fact.Issue, stored, task, merging)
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
// (record.StoredPlan.BaseOf), and else a task whose step at its place the version would run as
// another agent. It compares the version as givenRows would write it, without writing it, and keeps
// the branch of each task the generation already knows.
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
		if before != after {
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
			for i := range block.Steps {
				block.Steps[i].Key = record.AuthoredClaimKey(block.Steps[i].Key)
			}
		}
		held.Tasks = append(held.Tasks, block)
	}
	held.Roles = record.PlanRoles(stored.Roles)
	return held
}
