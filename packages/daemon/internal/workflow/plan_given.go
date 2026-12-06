package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// planGiven is the plan an owner gave with register_plan, stored at the generation the route gave
// it at: the issue's own, or 0 for an issue the daemon had not recorded, whose plan waits there for
// the issue's first step. It judges the version (versionRefusal), writes it (writeVersion),
// starts any ready work (afterVersion), ends waits on its approval if the version makes a retro
// or merge the acceptance (acceptWherePastSteps), and closes if no unfinished task is left
// (leaveWhereDone). A refusal writes nothing. intake.ApplyFact runs this for every give, whatever
// its id's mark, so a give is judged against the store as this transaction reads it: a version
// refused while its task ran is taken when given again after stop_task, the owner's plan given
// again at the generation the record holds meets the rules of a later version there, and a version
// a first step passed over since it was taken is judged again. A give of the version that runs, or
// that the generation's first step will run (versionRefusal), is answered taken: it writes nothing,
// but adds its giver to the givers of that version where the version names another
// (record.Store.AddPlanGiver). So a second delivery of a give taken writes nothing.
//
// Apply judged the plan already on the record as the fact reads it, since the route read the
// record, or Dispatch, before the fact lock (requestRefusal): a giver that owns the issue no
// longer is refused ISSUE_OUTSIDE_TREE there, and a plan of a run the issue has left
// PLAN_STALE_GENERATION.
func (e *Engine) planGiven(ctx context.Context, tx pgx.Tx, fact intake.PlanGiven) (intake.Result, error) {
	given, refusal, err := e.versionRefusal(ctx, tx, fact)
	if err != nil || refusal != nil {
		return intake.Result{Refusal: refusal, Unspent: refusal != nil}, err
	}
	if given.taken {
		return intake.Result{}, e.addGiver(ctx, tx, fact, given.stored.Version)
	}
	if earlier := given.passedOver; earlier != nil {
		if err := e.store.DeletePlan(ctx, tx, fact.Issue, earlier.Generation); err != nil {
			return intake.Result{}, err
		}
		e.logOnCommit(ctx, "workflow: a plan of an earlier owner is set aside for a plan its owner gave", "issue", fact.Issue,
			"generation", earlier.Generation, "version", earlier.Version, "document", earlier.ArtifactID, "giver", giversOf(*earlier))
	}
	written, err := e.writeVersion(ctx, tx, fact, given)
	if err != nil || !given.recorded {
		return intake.Result{}, err
	}
	if err := e.afterVersion(ctx, tx, fact, given, written); err != nil {
		return intake.Result{}, err
	}
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil || issue.Phase == phase.Done {
		return intake.Result{}, err
	}
	stored, err := e.store.Plan(ctx, tx, fact.Issue, issue.Generation)
	if err != nil || stored == nil || len(stored.Tasks) == 0 {
		return intake.Result{}, err
	}
	if err := e.acceptWherePastSteps(ctx, tx, *issue, stored); err != nil {
		return intake.Result{}, err
	}
	return intake.Result{}, e.leaveWhereDone(ctx, tx, *issue, stored)
}

// acceptWherePastSteps records the standing a version can change without moving a running task
// or releasing a hold. If a retro or merge is now the acceptance, no later entry is needed to
// end the waits on the issue's approval.
func (e *Engine) acceptWherePastSteps(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan) error {
	i := slices.IndexFunc(stored.Tasks, func(row record.PlanTask) bool {
		return row.State.RunningOrHeld() && row.Place.AfterSteps()
	})
	if i < 0 {
		return nil
	}
	row := stored.Tasks[i]
	s := scopeOfRow(issue, stored, row, stored.Merging())
	if !acceptsIssue(s) {
		return nil
	}
	walks := walksOf(issue.Key, stored)
	at, hold := derivedStanding(issue, walks, heldBeforeOver(walks))
	if issue.Phase != at || !sameHold(issue.Hold, hold) {
		// Use the aggregate as the old standing, so putStanding writes the new status too.
		s.issue = issue
		if _, err := e.putStanding(ctx, tx, &s, at, hold, stored); err != nil {
			return err
		}
	}
	acceptedAt := record.PhaseAt(s.walk.Line, row.Place, row.State)
	return e.endPendingOn(ctx, tx, issue.Key, movedAccepted(issue.Key, acceptedAt))
}

// sameHold says whether a and b, each nil for none, are one hold by what the derivation of an
// issue's standing sets (derivedStanding, record.TaskStanding): the phase it is from and its
// reason. The moment it began (record.Hold.Since) is the store's, which the derivation names none of.
func sameHold(a, b *record.Hold) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.From == b.From && a.Reason == b.Reason
}

// leaveWhereDone runs when a plan version leaves only finished tasks. It takes the issue into
// verifying if a done task holds its own merge, and closes the issue as done otherwise.
// It ends waits on the issue's approval request, since no later retro can end them.
func (e *Engine) leaveWhereDone(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan) error {
	if issue.Phase == phase.Verifying || !allTasksFinished(stored) {
		return nil
	}
	merged, pr, ok, err := e.doneTaskOfMerge(ctx, tx, issue, stored)
	if err != nil {
		return err
	}
	if ok {
		if err := e.endPendingOn(ctx, tx, issue.Key, movedAccepted(issue.Key, phase.Verifying)); err != nil {
			return err
		}
		return e.enterVerifying(ctx, tx, merged, TriggerPullRequestMerged, record.PhaseRow{}, pr)
	}
	s := scopeOfRow(issue, stored, stored.Tasks[0], stored.Merging())
	status := PhaseStatus(phase.Done)
	if err := e.status(ctx, tx, issue, status, ""); err != nil {
		return err
	}
	s.issue.Status = status
	at, hold := tasksStandingOn(s, stored)
	closed, err := e.putStanding(ctx, tx, &s, at, hold, stored)
	if err != nil {
		return err
	}
	if err := e.endPendingOn(ctx, tx, issue.Key, movedAccepted(issue.Key, phase.Done)); err != nil {
		return err
	}
	return e.leave(ctx, tx, closed, "done")
}

// doneTaskOfMerge returns the done task at the issue's recorded merge and that pull request.
func (e *Engine) doneTaskOfMerge(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan) (TaskScope, *record.PullRequest, bool, error) {
	if !issue.Merge.Merged() {
		return TaskScope{}, nil, false, nil
	}
	pr, err := e.pullRequestRow(ctx, tx, issue.Merge.Repo, issue.Merge.Number)
	if err != nil || !record.IssueMerged(pr) || pr.Issue != issue.Key {
		return TaskScope{}, nil, false, err
	}
	id, _ := record.TaskOf(pr.Task)
	task, ok := stored.TaskOf(id)
	if !ok || task.State != record.TaskDone || task.Place.Kind != record.PlaceMerge {
		return TaskScope{}, nil, false, nil
	}
	return scopeOfRow(issue, stored, task, []string{task.Task}), pr, true, nil
}

// addGiver adds fact's giver to the givers of held, the version in force that fact gives again
// (record.Store.AddPlanGiver), which writes nothing where held names that giver already: a give by
// an owner makes it a giver of the version, so the version is that owner's while it owns the issue
// (record.GivenByOwner), whatever becomes of the other givers. An add that changed the row is
// logged with the owner that gave it again (given_by) and the givers before it (giver, giversOf).
func (e *Engine) addGiver(ctx context.Context, tx pgx.Tx, fact intake.PlanGiven, held record.PlanVersion) error {
	added, err := e.store.AddPlanGiver(ctx, tx, fact.Issue, fact.Generation, fact.Plan.Version, fact.GivenBy, e.now())
	if err != nil || !added {
		return err
	}
	e.logOnCommit(ctx, "workflow: an owner's plan is given again by another owner", "issue", fact.Issue, "generation", fact.Generation,
		"version", fact.Plan.Version, "document", fact.Plan.ArtifactID, "given_by", fact.GivenBy, "giver", giversOf(held))
	return nil
}

// givenVersion is what versionRefusal read of a version it judged: the issue the record holds (nil
// for one it does not), whether the version is of the issue's own generation (recorded, false for
// a plan waiting at generation 0), the plan in force at the fact's generation (nil for none, and
// for one passedOver), and the tasks the version changes, adds or removes over it
// (plan.ChangedTasks), but a running task whose text alone it changes (plan.RunningChange), which
// keeps its steps and where it stands, as a task the version leaves as it was does. Those running
// tasks are textOnly, which the log of the version names. It also holds whether the version is
// the one in force (taken), which planGiven writes nothing of but its giver, and the version in
// force that only earlier owners gave, which planGiven deletes before it writes (passedOver, nil
// for none). source is the source the version is stored with (givenRows): the owner's, but for
// an issue whose group runs the project's default steps (takesNoPlan), whose one version taken
// changes nothing but the text of the task default and keeps the source default, as the steps it
// runs are still the project's.
type givenVersion struct {
	issue      *record.Issue
	recorded   bool
	stored     *record.StoredPlan
	changed    []string
	textOnly   []string
	source     string
	taken      bool
	passedOver *record.PlanVersion
}

// retextsAlone says whether the version changes nothing of the plan in force but the text of its
// running tasks: a plan is in force, the version changes, adds and removes no other task, and it
// changes the text of at least one running task.
func (g givenVersion) retextsAlone() bool {
	return g.stored != nil && len(g.changed) == 0 && len(g.textOnly) > 0
}

// retakesDefault says whether the version is the version in force (taken) as an issue whose group
// runs the project's default steps (takesNoPlan) stored it from its owner: one that changed
// nothing but the text of its running task default (retextsAlone), which keeps the source default
// (givenRows). An owner's version in force, one waiting at generation 0 among them, is not.
func (g givenVersion) retakesDefault() bool {
	return g.taken && g.stored.Version.Source == record.PlanSourceDefault
}

// versionRefusal judges fact's version, and answers what it read for the write, or the refusal.
// A generation's first plan is taken where its task has not started: an issue the daemon has not
// recorded, and one standing before its first step (beforeItsWork); each task waits at no act, and
// the opening of the gate starts the first step of its line (walk). An issue recorded with no plan
// rows whose work started ran before Legion took plans, and walks today's line to its end: its plan
// is refused. A plan given at generation 0, for an issue the route read unrecorded, of an issue the
// daemon recorded since, waits at generation 0 only while that issue stands before its first step
// with no plan rows at its own generation (waitsAtZero); once its first step took a plan, it is of
// a run that started without it, and is refused PLAN_STALE_GENERATION.
//
// Before the first step of the generation the version is given at, a version in force there that
// only earlier owners gave is one that step passes over (record.GivenByEarlierOwners, read through
// the engine's store as the first step reads it, passOverEarlierOwners), so the give is judged as
// the generation's first plan, and planGiven deletes that version before it writes (passedOver).
// The version in force as the judgement then reads it is the one the generation runs or the first
// step will run, and a give of that very version is answered taken (taken), whoever gave it
// before: it is no later version, and nothing of it is written but its giver (addGiver). An issue
// the daemon has not recorded has no tree to judge an earlier owner by, so its plan at generation
// 0 is judged as it stands, and its first step judges the givers once the issue is recorded.
//
// A later version is compared, task by task, with the version in force as its owner gave it
// (heldPlan, plan.ChangedTasks). A version of another document than the one the version in force
// was read from is refused, but over version 0 of the default steps, which no document wrote, and
// so is a version below it (laterVersionRefusal). Whatever the plan's count of tasks, a task the
// version adds waits, and each task it changes or removes must wait or be stopped, but for a
// running task whose text alone it changes, which it takes (plan.RunningChange): every other change
// of a running task, a held one among them, is refused, as is any change of a task that is done
// or left the workflow. A change elsewhere in the plan may change whether a task's work merges,
// but not once its retro or merge starts or is held, nor if it would leave a done task to merge
// work it did not merge (mergeChangeRefusals). A refusal of one task refuses the version whole,
// so a version that changes the text of one running task and the steps of another writes nothing.
// A plan given in a lingering tree is refused too, the version in force among them.
//
// A recorded issue whose group runs the project's default steps (groupOf, takesNoPlan) takes one
// kind of version from its owner: a later version that changes nothing but the text of a running
// task of the plan in force (retextsAlone), its task default. It is stored with the source
// default, not owner: the issue still runs the project's default steps, which its plan node and
// Dispatch's read of the project's plans say (planNode). A give of that version again is answered
// taken, as for any issue (retakesDefault), but a give of an owner's version in force, one waiting
// at generation 0 among them, is not. Every other version of it is answered PLAN_NOT_TAKEN once
// the comparison is made, in place of what the comparison answered: a version whose block default
// names steps is PLAN_NOT_TAKEN, not PLAN_REFUSED. So is a first plan, one given at generation 0
// for an issue the daemon recorded meanwhile among them, and no plan of it is stored. The group
// never changes, and the refusal writes nothing, so the same registration sent again gets the
// same answer, never the answer of a registration applied, which the route gives as the plan
// taken. An issue the daemon has not recorded has no draw yet; its plan waits at generation 0, and
// its first step passes it over where the issue's group takes none (planFirstStep).
func (e *Engine) versionRefusal(ctx context.Context, tx pgx.Tx, fact intake.PlanGiven) (givenVersion, *intake.Refusal, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil {
		return givenVersion{}, nil, err
	}
	// The route gives generation 0 to an issue it found unrecorded, and such a plan waits at
	// generation 0 for the issue's first step; recorded is a plan of the issue's own generation.
	given := givenVersion{issue: issue, recorded: issue != nil && fact.Generation != 0, changed: []string{}, source: record.PlanSourceOwner}
	if issue != nil && !given.recorded {
		waits, err := e.waitsAtZero(ctx, tx, *issue)
		if err != nil || !waits {
			return givenVersion{}, refusalUnless(err, intake.PlanStaleGeneration(fact.Issue, fact.Generation, issue.Generation)), err
		}
	}
	refusal, err := e.compareVersion(ctx, tx, fact, &given)
	if err != nil {
		return givenVersion{}, nil, err
	}
	if issue != nil {
		group, err := e.groupOf(ctx, tx, issue.Key)
		if err != nil {
			return givenVersion{}, nil, err
		}
		if takesNoPlan(group) {
			if refusal != nil || !(given.retextsAlone() || given.retakesDefault()) {
				return givenVersion{}, intake.PlanNotTaken(issue.Key, group), nil
			}
			given.source = record.PlanSourceDefault
		}
	}
	if refusal != nil {
		return givenVersion{}, refusal, nil
	}
	if issue != nil {
		lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree)
		if err != nil || lingers {
			return givenVersion{}, refusalUnless(err, refusedLingering(*issue, fmt.Sprintf("version %d of the owner's plan", fact.Plan.Version)).Refusal), err
		}
	}
	return given, nil, nil
}

// compareVersion reads into given the plan in force at fact's generation and what fact's version
// changes over it (versionRefusal's second and third paragraphs), and answers the refusal that
// comparison makes, nil for none. Before the generation's first step, a version in force that only
// earlier owners gave is passed over (passedOver), and the version is judged as the generation's
// first plan; a give of the version in force itself is taken (sameVersion), and compares nothing.
func (e *Engine) compareVersion(ctx context.Context, tx pgx.Tx, fact intake.PlanGiven, given *givenVersion) (*intake.Refusal, error) {
	var err error
	if given.stored, err = e.store.Plan(ctx, tx, fact.Issue, fact.Generation); err != nil {
		return nil, err
	}
	if given.stored != nil && given.issue != nil && beforeItsWork(*given.issue) {
		earlier, err := record.GivenByEarlierOwners(ctx, e.store, tx, given.stored.Version, *given.issue)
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
		return nil, nil
	}
	if given.taken = sameVersion(given.stored.Version, fact.Plan); given.taken {
		return nil, nil
	}
	if refusal := laterVersionRefusal(fact.Issue, given.stored.Version, fact.Plan); refusal != nil {
		return refusal, nil
	}
	held := heldPlan(given.stored)
	var running []plan.Refusal
	for _, id := range plan.ChangedTasks(held, fact.Plan) {
		taskID, _ := record.TaskOf(id)
		task, ok := given.stored.TaskOf(taskID)
		if !ok {
			given.changed = append(given.changed, id)
			continue
		}
		state := task.State
		if refusal := intake.FinishedTask(fact.Issue, id, state, intake.ChangeOfTask); refusal != nil {
			return refusal, nil
		}
		// A held task is read as a running one (record.TaskState.RunningOrHeld): it stands at its
		// place, as a running task of a held issue does.
		if !state.RunningOrHeld() {
			given.changed = append(given.changed, id)
			continue
		}
		if refusal := plan.RunningChange(held, fact.Plan, id); refusal != nil {
			running = append(running, *refusal)
			continue
		}
		given.textOnly = append(given.textOnly, id)
	}
	running, err = e.mergeChangeRefusals(ctx, tx, fact, given.stored, running)
	if err != nil {
		return nil, err
	}
	if given.issue != nil {
		moved, err := e.startedBasesMoved(*given.issue, fact, *given, running)
		if err != nil {
			return nil, err
		}
		running = append(running, moved...)
	}
	if len(running) > 0 {
		return intake.PlanRefused(running), nil
	}
	return nil, nil
}

// mergeChangeRefusals adds refusals where a version changes whether a task merges by itself.
// A step can end on the new line; a retro or merge that runs, waits for its agent, or is held
// cannot. A done task cannot start a merge it never made. Tasks already refused for a block
// change keep that reason alone.
func (e *Engine) mergeChangeRefusals(ctx context.Context, tx pgx.Tx, fact intake.PlanGiven, stored *record.StoredPlan, refused []plan.Refusal) ([]plan.Refusal, error) {
	was, will := stored.Merging(), plan.Merging(fact.Plan.Tasks)
	var prs []record.PullRequest
	var readPRs bool
	for _, task := range stored.Tasks {
		mergedByOldPlan, mergesByNewPlan := slices.Contains(was, task.Task), slices.Contains(will, task.Task)
		if mergedByOldPlan == mergesByNewPlan || slices.ContainsFunc(refused, func(r plan.Refusal) bool { return r.Task == task.Task }) {
			continue
		}
		switch {
		case task.State.RunningOrHeld() && task.Place.AfterSteps():
			refused = append(refused, intake.MergeOfStartedActChanged(task.Task, task.Place.Kind))
		case task.State == record.TaskDone && mergesByNewPlan:
			if !readPRs {
				var err error
				if prs, err = e.store.TaskPullRequestRows(ctx, tx, fact.Issue); err != nil {
					return nil, err
				}
				readPRs = true
			}
			if !record.WorkMerged(task.TaskID(), prs) {
				refused = append(refused, intake.DoneTaskWouldMerge(task.Task))
			}
		}
	}
	return refused, nil
}

// startedBasesMoved compares the version's pull request bases without writing it.
// The version keeps branch assignments for tasks the generation already knows.
func (e *Engine) startedBasesMoved(issue record.Issue, fact intake.PlanGiven, given givenVersion, refused []plan.Refusal) ([]plan.Refusal, error) {
	var started []record.PlanTask
	for _, task := range given.stored.Tasks {
		if task.State.RunningOrHeld() && !slices.ContainsFunc(refused, func(r plan.Refusal) bool { return r.Task == task.Task }) {
			started = append(started, task)
		}
	}
	if len(started) == 0 {
		return nil, nil
	}
	_, tasks, steps := givenRows(fact, given, e.cfg.DefaultSteps, e.cfg.Deployment, e.now())
	next := record.StoredPlan{Tasks: tasks, Steps: make(map[string][]record.PlanStep, len(tasks))}
	for i, task := range next.Tasks {
		if before, ok := given.stored.TaskOf(task.TaskID()); ok {
			next.Tasks[i].Branch = before.Branch
		}
	}
	for _, step := range steps {
		next.Steps[step.Task] = append(next.Steps[step.Task], step)
	}
	var reasons []plan.Refusal
	for _, task := range started {
		before, err := given.stored.BaseOf(issue, task.TaskID())
		if err != nil {
			return nil, err
		}
		after, err := next.BaseOf(issue, task.TaskID())
		if err != nil {
			return nil, err
		}
		if before != after {
			reasons = append(reasons, plan.Refusal{Task: task.Task, Reason: fmt.Sprintf(
				"task %s has started on the base %s, and this version would base it on %s: stop it with stop_task before you change its base.",
				task.Task, before, after)})
		}
	}
	return reasons, nil
}

// refusalUnless is refusal where err is nil, and nil where a read failed, which answers the error
// in its place.
func refusalUnless(err error, refusal *intake.Refusal) *intake.Refusal {
	if err != nil {
		return nil
	}
	return refusal
}

// writtenVersion is what writeVersion read of the version in force before it wrote fact's over
// it: each task of it that was stopped and that the version changes (stopped), and whether the
// run's work started (started): a task of the version in force stood at an act of its line. A first
// plan is taken only before the work (beforeItsWork), so without stored rows it did not.
type writtenVersion struct {
	stopped []string
	started bool
}

// writeVersion stores fact's version as the version in force (givenRows): each task it leaves as
// it was, and each running task whose text alone it changes, keeps its steps and where it stands,
// each other task it changes takes the steps its block now names, and each task it removes is
// deleted. Each step is named before the write from every plan_steps row of the issue
// (record.NameAgents), so a step keeps the name its place had; while no plan names a key but the
// owner's, each step is named for its role. It answers what it read of the version before.
func (e *Engine) writeVersion(ctx context.Context, tx pgx.Tx, fact intake.PlanGiven, given givenVersion) (writtenVersion, error) {
	version, tasks, steps := givenRows(fact, given, e.cfg.DefaultSteps, e.cfg.Deployment, e.now())
	earlier, err := e.store.PlanStepsOf(ctx, tx, fact.Issue)
	if err != nil {
		return writtenVersion{}, err
	}
	steps = record.NameAgents(earlier, steps, nil)
	var removed []string
	var written writtenVersion
	if given.stored != nil {
		for _, task := range given.stored.Tasks {
			if !slices.ContainsFunc(fact.Plan.Tasks, func(next plan.Task) bool { return next.ID == task.Task }) {
				removed = append(removed, task.Task)
			}
			if task.State == record.TaskStopped && slices.Contains(given.changed, task.Task) {
				written.stopped = append(written.stopped, task.Task)
			}
			written.started = written.started || task.Place.Started()
		}
	}
	if len(removed) > 0 {
		if err := e.store.DeleteTasks(ctx, tx, fact.Issue, fact.Generation, removed); err != nil {
			return writtenVersion{}, err
		}
	}
	if err := e.store.PutPlan(ctx, tx, version, tasks, steps); err != nil {
		return writtenVersion{}, err
	}
	e.logOnCommit(ctx, "workflow: an owner's plan is taken", "issue", fact.Issue, "generation", fact.Generation, "version", fact.Plan.Version,
		"document", fact.Plan.ArtifactID, "given_by", fact.GivenBy, "changed", given.changed, "text_only", given.textOnly)
	return written, nil
}

// afterVersion is what a version written on a recorded issue starts, whatever the plan's count of
// tasks. A version taken after the work started writes the run's plan node again, whole (planNode),
// before any task of it starts: the start wrote it at the version then in force, and the node names
// the plan the run walks now. A version taken before the work starts writes none, since the start
// writes the version in force. Each stop the version ends (stopsEnded) ends on the task read for
// it: where the work started, which the place of a task of the version before says
// (record.TaskPlace.Started), the task starts again at its first step where its needs are done, or
// waits for them (startAtFirstStep), and its worker is told which version did it; before the work
// starts it waits for its first step, as a task never stopped does (waitForFirstStep). Then, once
// the work started, each task whose needs are done starts (startReady), in the version's
// transaction: a task the version adds, and a task left waiting whose needs the version made done.
// Before the work starts nothing starts: the gate's opening starts each task whose needs are done
// (gateOpened). A running task whose text alone the version changes goes on where it stands, and
// nothing is written or sent for it: every start of it composed after the version reads the text
// from the plan in force (standingPart), and every start task sent for it after the version, a
// stored one among them, takes the text of its own task at its send (supervise's Deps.TaskText,
// SentTask). Each other running task the version leaves as it was goes on as it stood too.
func (e *Engine) afterVersion(ctx context.Context, tx pgx.Tx, fact intake.PlanGiven, given givenVersion, written writtenVersion) error {
	issue := *given.issue
	ended := stopsEnded(fact, given, written)
	if !written.started && len(ended) == 0 {
		return nil
	}
	// The plan is read once here, and again after the stops only where a stopped task was
	// restarted, which writes its rows.
	var stored *record.StoredPlan
	if written.started {
		var err error
		if stored, err = e.store.Plan(ctx, tx, issue.Key, issue.Generation); err != nil {
			return err
		}
		if recordsSteps(issue) {
			// The node is read on the plan's first task, on its scope (scopesOn).
			scopes := scopesOn(issue, stored)
			if err := e.writePlanOn(ctx, tx, issue, scopes[0].walk); err != nil {
				return err
			}
		}
	}
	for _, end := range ended {
		now, err := e.store.Issue(ctx, tx, issue.Key)
		if err != nil {
			return err
		}
		s, err := e.scopeOf(ctx, tx, *now, end.task)
		if err != nil {
			return err
		}
		reason := fmt.Sprintf("the owner gave version %d of the plan while task %s was stopped", fact.Plan.Version, strings.Join(end.stopped, ", "))
		if !written.started {
			err = e.waitForFirstStep(ctx, tx, s, reason)
		} else {
			err = e.startAtFirstStep(ctx, tx, s, reason)
		}
		if err != nil {
			return err
		}
	}
	if !written.started {
		return nil
	}
	now, err := e.store.Issue(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	if len(ended) > 0 {
		if stored, err = e.store.Plan(ctx, tx, issue.Key, issue.Generation); err != nil {
			return err
		}
	}
	return e.startReady(ctx, tx, *now, stored, "", fmt.Sprintf("the owner gave version %d of the plan", fact.Plan.Version))
}

// SentTask is held, a start's task that a claim holds, as its send gives it on stored, the plan in
// force of its run: with the text of the block of its own task as stored gives it now, in place of
// the text it was composed with (WithTaskText), the one rewrite of a start's task for a later text
// (the daemon's send-time read of a held task, supervise's Deps.TaskText). Its own task is task,
// the plan task its start named (record.SuperviseRequest.PlanTask, supervise.Delivery.PlanTask),
// the task of the step it was made for, whatever the plan's count of tasks, so no word of held is
// read for it: its continue line holds the issue's title, which a person wrote. A version that
// changes the text of another task, or that replaces its task with a task of another id, gives it
// no text of that other task. A held task that names no plan task calls SentTaskNamingNoTask,
// which reads the plan's one task where it holds one. A task whose own task stored no
// longer holds keeps the text its step was composed with, and so does a task that holds no owner's
// part (HoldsTaskText): the task of an issue with no plan rows, of the merge, an operator's own.
func SentTask(held string, task record.TaskID, stored *record.StoredPlan) string {
	own, ok := stored.TaskOf(task)
	if !ok {
		return held
	}
	return WithTaskText(held, own.BlockText)
}

// SentTaskNamingNoTask refreshes a legacy start from the plan's one task, if it has one.
func SentTaskNamingNoTask(held string, stored *record.StoredPlan) string {
	task, named := stored.OneTask()
	if !named {
		return held
	}
	return SentTask(held, task, stored)
}

// endedStop is a stop a version ends: the task of the version it ends on, and the stopped tasks of
// the version before that it ends, which the task's worker is told.
type endedStop struct {
	task    record.TaskID
	stopped []string
}

// stopsEnded is each stop fact's version ends, in task id order, whatever the plan's count of
// tasks: a stopped task the version changes and keeps ends its own stop; and a version that keeps
// no task of the version before replaces the plan whole, so each task it gives ends the stop of
// every stopped task it removes and starts as that one would have, told the version (the one task
// of a plan of one that a later version gives in place of its stopped task among them). A version
// that keeps a task gives its new tasks no stop to end: each starts when its needs are done
// (startReady). A stopped task the version removes is deleted (writeVersion) and starts nothing
// itself.
func stopsEnded(fact intake.PlanGiven, given givenVersion, written writtenVersion) []endedStop {
	holds := func(id record.TaskID) bool {
		return slices.ContainsFunc(fact.Plan.Tasks, func(next plan.Task) bool { return next.ID == id.String() })
	}
	var ended []endedStop
	var removed []string
	for _, task := range written.stopped {
		id, _ := record.TaskOf(task)
		if holds(id) {
			ended = append(ended, endedStop{task: id, stopped: []string{task}})
		} else {
			removed = append(removed, task)
		}
	}
	if len(removed) > 0 && !slices.ContainsFunc(given.stored.Tasks, func(row record.PlanTask) bool { return holds(row.TaskID()) }) {
		for _, next := range fact.Plan.Tasks {
			id, _ := record.TaskOf(next.ID)
			ended = append(ended, endedStop{task: id, stopped: removed})
		}
	}
	slices.SortFunc(ended, func(a, b endedStop) int { return strings.Compare(a.task.String(), b.task.String()) })
	return ended
}

// waitsAtZero says whether a plan given at generation 0 for issue, which the daemon recorded after
// the route read it unrecorded, still waits there for the issue's first step: the issue stands
// before that step (beforeItsWork), and its generation holds no plan the step keeps — none, or
// only one earlier owners gave (record.GivenByEarlierOwners), which the step passes over
// (passOverEarlierOwners) — so the step takes the newest plan its owner gave, or passes it over
// too for an issue whose group takes none (planFirstStep). Once a plan of the generation is the
// one its run walks, the default steps the step wrote or a plan of its owner's, the run went on
// without the one given at generation 0.
// versionRefusal reads the group only after this judgement, so a plan given at generation 0 for an
// issue whose group takes none is answered PLAN_STALE_GENERATION once its run went on, and
// PLAN_NOT_TAKEN while it still waits.
func (e *Engine) waitsAtZero(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error) {
	if !beforeItsWork(issue) {
		return false, nil
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return err == nil, err
	}
	return record.GivenByEarlierOwners(ctx, e.store, tx, stored.Version, issue)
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
// compared with (plan.ChangedTasks): each task's block, with the parent it names
// (record.PlanTask.ParentRef) and the steps it names. Those are its stored steps, but for a block
// that named none (record.PlanTask.StepsByDefault), whose stored steps are the default steps it
// runs, which a block naming them would differ from.
func heldPlan(stored *record.StoredPlan) plan.Plan {
	held := plan.Plan{ArtifactID: stored.Version.ArtifactID, Version: stored.Version.Version}
	for i := range stored.Tasks {
		task := &stored.Tasks[i]
		block := task.Block()
		if !task.StepsByDefault {
			block.Steps = record.NamedSteps(stored.Steps[task.Task])
		}
		held.Tasks = append(held.Tasks, block)
	}
	return held
}

// givenRows is the rows of fact's version, given at now, as versionRefusal read it (given): stored
// with given.source, over given.stored, the plan in force (nil for none), of which given.changed
// are the tasks it changes, adds or removes. Each task takes the version's block, and a task new
// to the generation waits at no act (PutPlan keeps where a task the generation holds stands). A
// task the version leaves as it was keeps its stored steps; any other task takes the steps its
// block names (StepsOf), or, for a block that names none, defaults, the project's default steps
// (Config.DefaultSteps), each with the type its role has in d, the engine's deployment
// (planSteps).
func givenRows(fact intake.PlanGiven, given givenVersion, defaults []plan.Step, d plan.Deployment, now time.Time) (record.PlanVersion, []record.PlanTask, []record.PlanStep) {
	version := record.PlanVersion{Issue: fact.Issue, Generation: fact.Generation, Version: fact.Plan.Version, ArtifactID: fact.Plan.ArtifactID,
		Source: given.source, GivenBy: fact.GivenBy, GivenAt: now}
	var tasks []record.PlanTask
	var steps []record.PlanStep
	for _, task := range fact.Plan.Tasks {
		tasks = append(tasks, record.PlanTask{Issue: fact.Issue, Generation: fact.Generation, Task: task.ID, PlanVersion: fact.Plan.Version,
			BlockText: task.Text, Needs: task.Needs, PartOf: task.PartOf, ParentRef: task.ParentRef, OwnerRole: task.Owner, Merges: task.Merges,
			StepsByDefault: !task.NamesSteps() && task.Owner == "", State: record.TaskWaiting})
		if given.stored != nil && !slices.Contains(given.changed, task.ID) {
			steps = append(steps, given.stored.Steps[task.ID]...)
			continue
		}
		id, _ := record.TaskOf(task.ID)
		steps = append(steps, planSteps(d, fact.Issue, fact.Generation, id, plan.StepsOf(task, defaults))...)
	}
	return version, tasks, steps
}
