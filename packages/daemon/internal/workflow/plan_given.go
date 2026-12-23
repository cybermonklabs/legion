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

func (e *Engine) planGiven(ctx context.Context, tx pgx.Tx, fact intake.PlanGiven) (intake.Result, error) {
	given, refusal, err := e.versionRefusal(ctx, tx, fact)
	if err != nil || refusal != nil {
		return intake.Result{Refusal: refusal, Unspent: refusal != nil}, err
	}
	if given.taken {
		e.warnUnattested(ctx, fact, given.warned)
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
	if err != nil {
		return intake.Result{}, err
	}
	e.warnUnattested(ctx, fact, given.warned)
	if !given.recorded {
		return intake.Result{}, nil
	}
	if err := e.endSinksHold(ctx, tx, *given.issue, fact.Plan.Version); err != nil {
		return intake.Result{}, err
	}
	return intake.Result{}, e.afterVersion(ctx, tx, fact, given, written)
}

func (e *Engine) addGiver(ctx context.Context, tx pgx.Tx, fact intake.PlanGiven, held record.PlanVersion) error {
	added, err := e.store.AddPlanGiver(ctx, tx, fact.Issue, fact.Generation, fact.Plan.Version, fact.GivenBy, e.now())
	if err != nil || !added {
		return err
	}
	e.logOnCommit(ctx, "workflow: an owner's plan is given again by another owner", "issue", fact.Issue, "generation", fact.Generation,
		"version", fact.Plan.Version, "document", fact.Plan.ArtifactID, "given_by", fact.GivenBy, "giver", giversOf(held))
	return nil
}

type givenVersion struct {
	issue      *record.Issue
	recorded   bool
	released   bool
	stored     *record.StoredPlan
	changed    []string
	textOnly   []string
	source     string
	taken      bool
	passedOver *record.PlanVersion
	unread     bool
	version    record.PlanVersion
	tasks      []record.PlanTask
	steps      []record.PlanStep
	unattested []plan.Refusal
	warned     []plan.Refusal
}

func (g givenVersion) retextsAlone() bool {
	return g.stored != nil && len(g.changed) == 0 && len(g.textOnly) > 0
}

func (g givenVersion) retakesDefault() bool {
	return g.taken && g.stored.Version.Source == record.PlanSourceDefault
}

func (g givenVersion) writesAnew(task string) bool {
	return g.stored == nil || slices.Contains(g.changed, task)
}

func (e *Engine) versionRefusal(ctx context.Context, tx pgx.Tx, fact intake.PlanGiven) (givenVersion, *intake.Refusal, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil {
		return givenVersion{}, nil, err
	}
	given := givenVersion{issue: issue, recorded: issue != nil && fact.Generation != 0, changed: []string{}, source: record.PlanSourceOwner}
	if issue != nil && !given.recorded {
		if given.released, err = e.releasedToFirstStep(ctx, tx, *issue, fact.Adopting); err != nil {
			return givenVersion{}, nil, err
		}
		waits := given.released
		if !waits {
			if waits, err = e.waitsAtZero(ctx, tx, *issue); err != nil {
				return givenVersion{}, nil, err
			}
		}
		if !waits {
			return givenVersion{}, intake.PlanStaleGeneration(fact.Issue, fact.Generation, issue.Generation), nil
		}
	}
	refusal, err := e.compareVersion(ctx, tx, fact, &given)
	if err != nil {
		return givenVersion{}, nil, err
	}
	if issue != nil && !given.unread {
		group, err := e.groupOf(ctx, tx, issue.Key)
		if err != nil {
			return givenVersion{}, nil, err
		}
		if takesNoPlan(group) {
			if refusal != nil || !(given.retextsAlone() || given.retakesDefault()) {
				return givenVersion{}, intake.PlanNotTaken(issue.Key, group), nil
			}
			given.source = given.stored.Version.Source
		}
	}
	if refusal != nil {
		e.refusedUnattested(ctx, fact, given.unattested)
		return givenVersion{}, refusal, nil
	}
	if issue != nil {
		judged := *issue
		if given.released {
			judged.Tree = fact.Adopting
		}
		lingers, err := record.TreeLingers(ctx, e.store, tx, judged.Tree)
		if err != nil || lingers {
			return givenVersion{}, refusalUnless(err, refusedLingering(judged, fmt.Sprintf("version %d of the owner's plan", fact.Plan.Version)).Refusal), err
		}
	}
	if given.taken {
		return given, nil, nil
	}
	given.version, given.tasks, given.steps = givenRows(fact, given, e.cfg.DefaultSteps, e.cfg.Deployment, e.now())
	earlier, err := e.store.PlanStepsOf(ctx, tx, fact.Issue)
	if err != nil {
		return givenVersion{}, nil, err
	}
	held, err := e.store.KeyNames(ctx, tx, fact.Issue)
	if err != nil {
		return givenVersion{}, nil, err
	}
	var claims record.NameClaims
	if issue != nil {
		if claims, err = e.nameClaims(ctx, tx, *issue); err != nil {
			return givenVersion{}, nil, err
		}
	}
	named := record.NameAgents(earlier, held, claims, given.steps)
	for i := range named {
		if !given.writesAnew(named[i].Task) {
			named[i].Agent = given.steps[i].Agent
		}
	}
	given.steps = named
	if !e.cfg.Deployment.PodSlots && len(e.cfg.Deployment.PodVolumes) == 0 && !e.cfg.Deployment.GHDirBesideFiles {
		return given, nil, nil
	}
	slots := record.AssignedPlanSlots(ctx, given.steps, claims, e.cfg.Deployment, fact.Plan.Roles)
	if refused := plan.AssignedSlotRefusals(fact.Plan, e.cfg.Deployment, slots); len(refused) != 0 {
		return givenVersion{}, intake.PlanRefused(refused), nil
	}
	return given, nil, nil
}

func (e *Engine) nameClaims(ctx context.Context, tx pgx.Tx, issue record.Issue) (record.NameClaims, error) {
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return nil, fmt.Errorf("the claims of %s: %w", issue.Key, err)
	}
	claims, err := e.store.IssueClaims(ctx, tx, project, issue.Key)
	if err != nil {
		return nil, err
	}
	return record.NameClaimsOf(claims), nil
}

func (e *Engine) compareVersion(ctx context.Context, tx pgx.Tx, fact intake.PlanGiven, given *givenVersion) (*intake.Refusal, error) {
	var err error
	var work issueWork
	if given.stored, err = e.store.Plan(ctx, tx, fact.Issue, fact.Generation); err != nil {
		return nil, err
	}
	judged := given.issue
	if given.released {
		released := *judged
		released.Tree = fact.Adopting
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
			if refusal, err := e.firstPlanRefusal(ctx, tx, &fact, judged, &work); err != nil || refusal != nil {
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
		if !given.recorded && judged != nil && !slices.Contains(given.stored.Version.Givers(), fact.GivenBy) {
			return e.firstPlanRefusal(ctx, tx, &fact, judged, &work)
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
		if refusal, err := e.firstPlanRefusal(ctx, tx, &fact, judged, &work); err != nil || refusal != nil {
			return refusal, err
		}
	}
	held := heldPlan(given.stored, fact.Held)
	changed := plan.ChangedTasks(held, fact.Plan)
	var refused []plan.Refusal
	for _, id := range changed {
		task, ok := given.stored.TaskOf(id)
		if !ok {
			given.changed = append(given.changed, id)
			continue
		}
		if !slices.ContainsFunc(fact.Plan.Tasks, func(next plan.Task) bool { return next.ID == id }) {
			finished, reason, err := e.removalRefusal(ctx, tx, judged, &fact, task, &work)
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
		if !state.RunningOrHeld() && state != record.TaskPassed {
			given.changed = append(given.changed, id)
			continue
		}
		if refusal := plan.RunningChange(held, fact.Plan, id); refusal != nil && !e.definesRefusedRole(fact, given.stored, task, held) {
			refused = append(refused, *refusal)
			continue
		}
		given.textOnly = append(given.textOnly, id)
	}
	stored := given.stored.StepTypes()
	kept := plan.StepTypes{}
	for task, types := range stored {
		if _, found := slices.BinarySearch(changed, task); !found || slices.Contains(given.textOnly, task) {
			kept[task] = types
		}
	}
	unattested, warned := plan.UnattestedSince(fact.Plan, held, e.cfg.Deployment, stored, kept)
	given.warned = warned
	refused = append(refused, mergeMovedFromRunning(given.stored, fact.Plan, refused)...)
	refused = append(refused, mergeMovedToPassed(given.stored, fact.Plan, refused)...)
	if given.issue != nil {
		moved, err := e.startedTasksMoved(*given.issue, fact, *given, refused)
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

func refusalUnless(err error, refusal *intake.Refusal) *intake.Refusal {
	if err != nil {
		return nil
	}
	return refusal
}

type writtenVersion struct {
	stopped []string
	started bool
}

func (e *Engine) writeVersion(ctx context.Context, tx pgx.Tx, fact intake.PlanGiven, given givenVersion) (writtenVersion, error) {
	version, tasks, steps := given.version, given.tasks, given.steps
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
	if given.recorded {
		if binding := given.issue.LiveSlotBinding(); binding != nil && slices.Contains(given.changed, binding.Task) {
			if err := e.endSlotBinding(ctx, tx, given.issue); err != nil {
				return writtenVersion{}, err
			}
		}
	}
	if given.recorded && given.stored != nil {
		if merging, ok := given.stored.MergingTask(); ok && !slices.Equal(plan.Sinks(fact.Plan.Tasks), []string{merging}) {
			if err := e.endRetroBesideMerge(ctx, tx, *given.issue, record.RetroEndMergeMoved); err != nil {
				return writtenVersion{}, err
			}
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
	if err := e.store.PutPlanRoles(ctx, tx, fact.Issue, fact.Generation, fact.Plan.Version, roleRows(fact)); err != nil {
		return writtenVersion{}, err
	}
	e.logOnCommit(ctx, "workflow: an owner's plan is taken", "issue", fact.Issue, "generation", fact.Generation, "version", fact.Plan.Version,
		"document", fact.Plan.ArtifactID, "given_by", fact.GivenBy, "changed", given.changed, "text_only", given.textOnly)
	return written, nil
}

func (e *Engine) afterVersion(ctx context.Context, tx pgx.Tx, fact intake.PlanGiven, given givenVersion, written writtenVersion) error {
	issue := *given.issue
	ended := stopsEnded(fact, given, written)
	if !written.started && len(ended) == 0 {
		return nil
	}
	var stored *record.StoredPlan
	if written.started {
		var err error
		if stored, err = e.store.Plan(ctx, tx, issue.Key, issue.Generation); err != nil {
			return err
		}
		if recordsSteps(issue) {
			if err := e.writePlanOn(ctx, tx, issue, stored); err != nil {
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
	if err := e.startReady(ctx, tx, *now, stored, "", fmt.Sprintf("the owner gave version %d of the plan", fact.Plan.Version)); err != nil {
		return err
	}
	return e.coreEvents.HandBack(ctx, tx, issue.Key)
}

// SentTask is held, a start's task that a claim holds, as its send gives it on stored, the plan in
// force of its run: with the text of the block of its own task as stored gives it now, in place of
// the text it was composed with (WithTaskText), the one rewrite of a start's task for a later text
// (the daemon's send-time read of a held task, supervise's Deps.TaskText). Its own task is task,
// the plan task its start named (record.SuperviseRequest.PlanTask, supervise.Delivery.PlanTask),
// the task of the step it was made for, whatever the plan's count of tasks, so no word of held is
// read for it: its continue line holds the issue's title, which a person wrote. A version that
// changes the text of another task, or that replaces its task with a task of another id, gives it
// no text of that other task. A held task that names no plan task, which a release before this
// one queued, when every plan held one task, is read at this send as of the task that works on
// the issue's own branch (record.StoredPlan.TaskOfBranch of claim.IssueBranch, for the issue the
// plan is of, with no repository to weigh, since no pull request is read): the task of a plan of
// one task, which takes that branch at its start and keeps it when a later version adds tasks.
// A task whose own task stored no longer holds keeps the text its step was composed with, and so
// does a task that holds no owner's part (HoldsTaskText): the task of an issue with no plan rows,
// of the merge, an operator's own.
func SentTask(held, task string, stored *record.StoredPlan) string {
	if task == "" {
		key := stored.Version.Issue
		task, _ = stored.TaskOfBranch(record.Issue{Key: key}, "", claim.IssueBranch(key))
	}
	own, ok := stored.TaskOf(task)
	if !ok {
		return held
	}
	return WithTaskText(held, own.BlockText)
}

type endedStop struct {
	task    string
	stopped []string
}

func stopsEnded(fact intake.PlanGiven, given givenVersion, written writtenVersion) []endedStop {
	holds := func(id string) bool {
		return slices.ContainsFunc(fact.Plan.Tasks, func(next plan.Task) bool { return next.ID == id })
	}
	var ended []endedStop
	var removed []string
	for _, task := range written.stopped {
		if holds(task) {
			ended = append(ended, endedStop{task: task, stopped: []string{task}})
		} else {
			removed = append(removed, task)
		}
	}
	if len(removed) > 0 && !slices.ContainsFunc(given.stored.Tasks, func(row record.PlanTask) bool { return holds(row.Task) }) {
		for _, next := range fact.Plan.Tasks {
			ended = append(ended, endedStop{task: next.ID, stopped: removed})
		}
	}
	slices.SortFunc(ended, func(a, b endedStop) int { return strings.Compare(a.task, b.task) })
	return ended
}

func (e *Engine) waitsAtZero(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error) {
	if reenters, err := record.ReentersAtFirstStep(ctx, e.store, tx, issue); err != nil || reenters {
		return reenters, err
	}
	if !beforeItsWork(issue) {
		return false, nil
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return err == nil, err
	}
	return record.GivenByEarlierOwners(ctx, e.store, tx, stored.Version, issue)
}

func sameVersion(held record.PlanVersion, next plan.Plan) bool {
	return held.ArtifactID != "" && held.ArtifactID == next.ArtifactID && held.Version == next.Version
}

func laterVersionRefusal(issue string, held record.PlanVersion, next plan.Plan) *intake.Refusal {
	if held.ArtifactID != "" && next.ArtifactID != held.ArtifactID {
		return intake.PlanDocumentChanged(issue, held.ArtifactID)
	}
	if next.Version <= held.Version {
		return intake.PlanVersionOld(issue, held.Version, next.Version)
	}
	return nil
}

func heldPlan(stored *record.StoredPlan, read intake.HeldPlan) plan.Plan {
	held := plan.Plan{ArtifactID: stored.Version.ArtifactID, Version: stored.Version.Version}
	for i := range stored.Tasks {
		task := &stored.Tasks[i]
		block := task.Block()
		if readBlock, ok := read.TaskOf(task.Task); ok {
			block.PartOf, block.ParentRef, block.Owner = readBlock.PartOf, readBlock.ParentRef, readBlock.Owner
		}
		if !task.StepsByDefault {
			block.Steps = record.NamedSteps(stored.Steps[task.Task])
		}
		held.Tasks = append(held.Tasks, block)
	}
	held.Roles = record.PlanRoles(stored.Roles)
	return held
}

func givenRows(fact intake.PlanGiven, given givenVersion, defaults []plan.Step, d plan.Deployment, now time.Time) (record.PlanVersion, []record.PlanTask, []record.PlanStep) {
	version := record.PlanVersion{Issue: fact.Issue, Generation: fact.Generation, Version: fact.Plan.Version, ArtifactID: fact.Plan.ArtifactID,
		Source: given.source, GivenBy: fact.GivenBy, GivenAt: now, Added: addedTasks(given.stored, fact.Plan)}
	roles := plan.RolesOf(fact.Plan, d)
	var tasks []record.PlanTask
	var steps []record.PlanStep
	for _, task := range fact.Plan.Tasks {
		tasks = append(tasks, record.PlanTask{Issue: fact.Issue, Generation: fact.Generation, Task: task.ID, PlanVersion: fact.Plan.Version,
			BlockText: task.Text, Needs: task.Needs, Merges: task.Merges,
			StepsByDefault: !task.NamesSteps() && task.Owner == "", State: record.TaskWaiting})
		if !given.writesAnew(task.ID) {
			steps = append(steps, given.stored.Steps[task.ID]...)
			continue
		}
		steps = append(steps, planSteps(roles, fact.Issue, fact.Generation, task.ID, plan.StepsOf(task, defaults))...)
	}
	return version, tasks, steps
}

func addedTasks(stored *record.StoredPlan, next plan.Plan) []string {
	added := []string{}
	for _, task := range next.Tasks {
		if _, held := stored.TaskOf(task.ID); !held {
			added = append(added, task.ID)
		}
	}
	return added
}

func roleRows(fact intake.PlanGiven) []record.PlanRole {
	roles := make([]record.PlanRole, len(fact.Plan.Roles))
	for i, role := range fact.Plan.Roles {
		roles[i] = record.PlanRole{Issue: fact.Issue, Generation: fact.Generation, Role: role.Name, PlanVersion: fact.Plan.Version,
			Type: role.Type, Model: role.Model, Prompt: role.Prompt}
	}
	return roles
}
