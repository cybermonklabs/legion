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
		return intake.Result{}, e.addGiver(ctx, tx, fact, given.stored.Version)
	}
	if earlier := given.passedOver; earlier != nil {
		if err := e.store.DeletePlan(ctx, tx, fact.Issue, earlier.Generation); err != nil {
			return intake.Result{}, err
		}
		e.logOnCommit(ctx, "workflow: a plan of an earlier owner is set aside for a plan its owner gave", "issue", fact.Issue,
			"generation", earlier.Generation, "version", earlier.Version, "document", earlier.ArtifactID, "giver", giversOf(*earlier))
	}
	if given.issue != nil && given.issue.OwnState == record.IssueVerifying {
		if err := e.coreEvents.NameVerifyingTask(ctx, tx, fact.Issue); err != nil {
			return intake.Result{}, err
		}
	}
	written, err := e.writeVersion(ctx, tx, fact, given)
	if err != nil || !given.recorded {
		return intake.Result{}, err
	}
	verifies, err := e.coreEvents.TaskVerifies(ctx, tx, fact.Issue)
	if err != nil {
		return intake.Result{}, err
	}
	if changed, err := e.versionChange(ctx, tx, fact, given, verifies); err != nil || changed {
		return intake.Result{}, err
	}
	return intake.Result{}, e.afterVersion(ctx, tx, fact, given, written, verifies)
}

func (e *Engine) versionChange(ctx context.Context, tx pgx.Tx, fact intake.PlanGiven, given givenVersion, verifies bool) (bool, error) {
	issue := *given.issue
	added := addedTasks(given, fact.Plan)
	if !verifies || !record.InWorkflow(issue) || record.OnNextChange(issue) || given.stored == nil || len(added) == 0 {
		return false, nil
	}
	request := Request{Requester: claim.RoleArchitect,
		Text: fmt.Sprintf("Version %d of the plan adds task %s.", fact.Plan.Version, strings.Join(added, ", "))}
	inPlace, err := e.RequestInPlace(ctx, tx, issue)
	if err != nil {
		return false, err
	}
	if !inPlace {
		return true, e.KeepRequest(ctx, tx, issue, request)
	}
	started, err := e.StartRequestedChange(ctx, tx, issue.Key, request, ChangeInPlace(issue))
	return started != nil, err
}

type VersionCarry struct {
	from     uint64
	unmerged []string
}

func (e *Engine) pendingVersion(ctx context.Context, tx pgx.Tx, issue record.Issue) (*VersionCarry, error) {
	if issue.OwnState != record.IssueVerifying {
		return nil, nil
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return nil, err
	}
	if !holdsWaitingTask(stored) {
		return nil, nil
	}
	carry := &VersionCarry{from: issue.Generation}
	for _, task := range stored.Tasks {
		if !task.State.StepsPassed() {
			continue
		}
		merged, err := e.ownPullRequestMerged(ctx, tx, issue, stored, task)
		if err != nil {
			return nil, err
		}
		if task.PassedHead == "" || !merged {
			carry.unmerged = append(carry.unmerged, task.Task)
		}
	}
	return carry, nil
}

func holdsWaitingTask(stored *record.StoredPlan) bool {
	return stored != nil && slices.ContainsFunc(stored.Tasks, func(task record.PlanTask) bool { return task.State == record.TaskWaiting })
}

func (e *Engine) carryVersion(ctx context.Context, tx pgx.Tx, key string, carry *VersionCarry, started *record.Issue) error {
	if carry == nil || started == nil {
		return nil
	}
	if err := e.store.CarryPlan(ctx, tx, key, carry.from, started.Generation, true); err != nil {
		return err
	}
	if err := e.store.MarkEndedUnmerged(ctx, tx, key, started.Generation, carry.unmerged); err != nil {
		return err
	}
	if err := e.store.CarryRunRules(ctx, tx, key, carry.from, started.Generation); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a next change carries the plan a version wrote while the issue stood in verifying", "issue", key,
		"generation", started.Generation, "from", carry.from, "ended_unmerged", carry.unmerged)
	return nil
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
	issue       *record.Issue
	recorded    bool
	released    bool
	stored      *record.StoredPlan
	changed     []string
	textOnly    []string
	preparation []string
	taskDiff    plan.TaskChanges
	source      string
	taken       bool
	passedOver  *record.PlanVersion
	unread      bool
	version     record.PlanVersion
	tasks       []record.PlanTask
	steps       []record.PlanStep
}

func (g givenVersion) retextsAlone() bool {
	return g.stored != nil && len(g.changed) == 0 && len(g.preparation) == 0 && len(g.textOnly) > 0
}

func (g givenVersion) retakesDefault() bool {
	return g.taken && g.stored.Version.Source == record.PlanSourceDefault
}

func (g givenVersion) writesAnew(task string) bool {
	return g.stored == nil || slices.Contains(g.changed, task) || slices.Contains(g.preparation, task)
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
	refusal, err := e.compareVersion(ctx, tx, &fact, &given)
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
		} else if slices.Contains(given.preparation, named[i].Task) {
			task, _ := given.stored.TaskOf(named[i].Task)
			pos := named[i].Position
			switch {
			case pos < task.Place.Position:
				named[i].Agent = given.stored.Steps[task.Task][pos-1].Agent
			case pos > task.Place.Position:
				named[i].Agent = given.stored.Steps[task.Task][pos-2].Agent
			}
		}
	}
	given.steps = named
	if !e.cfg.Deployment.PodSlots && len(e.cfg.Deployment.PodVolumes) == 0 && !e.cfg.Deployment.GHDirBesideFiles {
		return given, nil, nil
	}
	slots := record.AssignedPlanSlots(given.steps, claims, fact.Plan.Roles)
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
			written.started = written.started || task.Place.Started()
			if given.taskDiff.Removes(task.Task) {
				removed = append(removed, task.Task)
			}
			if !given.taskDiff.Replaces(task.Task) && task.State == record.TaskStopped && slices.Contains(given.changed, task.Task) {
				written.stopped = append(written.stopped, task.Task)
			}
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
		if merging, ok := given.stored.MergingTask(); ok && !slices.Equal(plan.Merging(fact.Plan.Tasks), []string{merging}) {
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
	for _, id := range given.preparation {
		task, _ := given.stored.TaskOf(id)
		if err := e.store.MoveTask(ctx, tx, task.ID, task.Place, task.State); err != nil {
			return writtenVersion{}, err
		}
	}
	e.logOnCommit(ctx, "workflow: an owner's plan is taken", "issue", fact.Issue, "generation", fact.Generation, "version", fact.Plan.Version,
		"document", fact.Plan.ArtifactID, "given_by", fact.GivenBy, "changed", given.changed, "text_only", given.textOnly)
	return written, nil
}

func (e *Engine) afterVersion(ctx context.Context, tx pgx.Tx, fact intake.PlanGiven, given givenVersion, written writtenVersion, verifies bool) error {
	issue := *given.issue
	if verifies {
		e.logOnCommit(ctx, "workflow: a version of an issue whose task verifies starts nothing", "issue", issue.Key,
			"generation", issue.Generation, "version", fact.Plan.Version)
		return nil
	}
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
	for _, id := range given.preparation {
		s, err := e.scopeOf(ctx, tx, *now, id)
		if err != nil {
			return err
		}
		previous, _ := given.stored.TaskOf(id)
		reason := fmt.Sprintf("The owner added the step that prepares task %s's branch in version %d of the plan.", id, fact.Plan.Version)
		if err := e.start(ctx, tx, s, s.walk.endingRole(s.walk.placePhase()),
			record.WaitedStart{StartReport: previous.StartReport, StartReason: reason, StepWaitFrom: previous.StepWaitFrom}, taskPull{}); err != nil {
			return err
		}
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

func givenRows(fact intake.PlanGiven, given givenVersion, defaults []plan.Step, d plan.Deployment, now time.Time) (record.PlanVersion, []record.PlanTask, []record.PlanStep) {
	version := record.PlanVersion{Issue: fact.Issue, Generation: fact.Generation, Version: fact.Plan.Version, ArtifactID: fact.Plan.ArtifactID,
		Source: given.source, GivenBy: fact.GivenBy, GivenAt: now, Added: addedTasks(given, fact.Plan)}
	roles := plan.RolesOf(fact.Plan, d)
	var tasks []record.PlanTask
	var steps []record.PlanStep
	for _, task := range fact.Plan.Tasks {
		blockID := task.BlockID
		if given.stored != nil && (given.source == record.PlanSourceDefault || given.stored.Version.Source == record.PlanSourceDefault) {
			if held, ok := given.stored.TaskOf(task.ID); ok {
				blockID = held.BlockID
			}
		}
		tasks = append(tasks, record.PlanTask{Issue: fact.Issue, Generation: fact.Generation, Task: task.ID, PlanVersion: fact.Plan.Version,
			BlockID: blockID, BlockText: task.Text, Needs: task.Needs, Merges: task.Merges, MergeVeto: task.MergeVeto,
			StepsByDefault: !task.NamesSteps() && task.Owner == "", State: record.TaskWaiting})
		if !given.writesAnew(task.ID) {
			steps = append(steps, given.stored.Steps[task.ID]...)
			continue
		}
		steps = append(steps, planSteps(roles, fact.Issue, fact.Generation, task.ID, plan.StepsOf(task, defaults))...)
	}
	return version, tasks, steps
}

func addedTasks(given givenVersion, next plan.Plan) []string {
	added := []string{}
	for _, task := range next.Tasks {
		if _, held := given.stored.TaskOf(task.ID); !held || given.taskDiff.Replaces(task.ID) {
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
