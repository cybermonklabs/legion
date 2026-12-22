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

// planGiven is the plan an owner gave with register_plan, stored at the generation the route gave
// it at: the issue's own, or 0 for an issue the daemon had not recorded, whose plan waits there for
// the issue's first step. It has three parts, each its own function: the judgement of the version
// (versionRefusal), its write (writeVersion), and what the write starts on a recorded issue
// (afterVersion). Each refusal writes nothing. intake.ApplyFact runs this for every give, whatever
// its id's mark, so a give is judged against the store as this transaction reads it: a version
// refused while its task ran is judged again when given again after stop_task, the owner's plan given
// again at the generation the record holds meets the rules of a later version there, and a version
// a first step passed over since it was taken is judged again. A give of the version that runs, or
// that the generation's first step will run (versionRefusal), is answered taken: it writes nothing,
// but adds its giver to the givers of that version where the version names another
// (record.Store.AddPlanGiver). So a second delivery of a give taken writes nothing.
//
// A version written records the tasks it adds over the version in force that versionRefusal read
// (givenRows, record.PlanVersion.Added), which no later write of the version changes. register_plan
// reads them back once the fact is taken (record.Store.PlanAdded), for a give of the version in
// force as for its first, so a give again is answered what the first was.
//
// A version written over a plan that held its recorded issue for its unrecorded needs
// (record.HoldPlanSinks) ends that hold before the write starts anything (endSinksHold): every
// version intake takes records the needs of a plan of two or more tasks, and a held issue is judged
// as any other, so its architect's version is never refused for the hold.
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
	// Rows that name no task the verifying stands over (a release before the name, or an older
	// daemon after its migration) read it over the plan's sink, which the write below can move: the
	// task is named first, while the sink still reads it.
	if given.issue != nil && given.issue.OwnState == record.IssueVerifying {
		if err := e.coreEvents.NameVerifyingTask(ctx, tx, fact.Issue); err != nil {
			return intake.Result{}, err
		}
	}
	written, err := e.writeVersion(ctx, tx, fact, given)
	if err != nil || !given.recorded {
		return intake.Result{}, err
	}
	if err := e.tellInertAttests(ctx, tx, fact, given.stored); err != nil {
		return intake.Result{}, err
	}
	if err := e.endSinksHold(ctx, tx, *given.issue, fact.Plan.Version); err != nil {
		return intake.Result{}, err
	}
	if err := e.keepStartedBases(ctx, tx, fact.Issue, given.stored); err != nil {
		return intake.Result{}, err
	}
	if err := e.oweVersionMerges(ctx, tx, fact.Issue, given.stored, fact.Plan.Version); err != nil {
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

// versionChange is what a version that adds a task does while a task of the recorded issue
// verifies (verifies, CoreEvents.TaskVerifies: the issue's close waits over the task its verifying
// stands over), in the workflow and with no change open: it starts one next change of the issue,
// and the version's tasks run inside it, never at the generation whose work ended. The change
// starts by the rule of new work on an issue whose work merged (D17), applied before the close:
// where the issue starts its change in place (RequestInPlace), the change starts now
// (StartRequestedChange), carrying the version's request, at the next generation, and the plan the
// version wrote goes on in it (pendingVersion, carryVersion). The added tasks wait at no act until
// the change's gate opens, whose first step keeps the rows its generation holds (planFirstStep) and
// starts each ready task (startReady). Where the issue's change is admission's to place, the
// request is kept for it (KeepRequest) and nothing starts now: the judge of the close starts that
// change once the tree runs (startChangeIfDue), and carries the plan the same way. It answers
// whether the version is the change's: false for every other version, which afterVersion takes.
func (e *Engine) versionChange(ctx context.Context, tx pgx.Tx, fact intake.PlanGiven, given givenVersion, verifies bool) (bool, error) {
	issue := *given.issue
	added := addedTasks(given.stored, fact.Plan)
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
	carry, err := e.pendingVersion(ctx, tx, issue)
	if err != nil {
		return false, err
	}
	started, err := e.StartRequestedChange(ctx, tx, issue.Key, request, ChangeInPlace(issue))
	if err != nil || started == nil {
		return started != nil, err
	}
	return true, e.carryVersion(ctx, tx, issue.Key, carry, started)
}

// versionCarry is what the next change of an issue in verifying carries of the plan in force where a
// version added a task to it (pendingVersion): the generation it is carried from, and the tasks whose
// work did not merge in the run that ended there.
type versionCarry struct {
	from     uint64
	unmerged []string
}

// pendingVersion reads, before a next change of issue starts, whether the plan in force at its
// generation holds a task that waits at no act: while a task verifies only a version written after
// the run's work ended adds one (versionChange). It answers nil where none waits. Otherwise it
// answers the carry, with each task whose steps passed in that run and whose work did not merge
// there, its passed head empty or its own pull request not merged as the issue's work
// (ownPullRequestMerged). The read comes before the change's start, whose clear deletes that run's
// pull request rows (record.Store.ClearChangeGeneration). A task that never ran there is the
// change's own work and is not marked.
func (e *Engine) pendingVersion(ctx context.Context, tx pgx.Tx, issue record.Issue) (*versionCarry, error) {
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return nil, err
	}
	if !holdsWaitingTask(stored) {
		return nil, nil
	}
	carry := &versionCarry{from: issue.Generation}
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

// holdsWaitingTask says whether stored holds a task that waits at no act (record.TaskWaiting). In
// verifying only a version written after the run's work ended adds one, and while it waits that
// version's request is kept (versionChange, KeepRequest): its change has not opened yet.
func holdsWaitingTask(stored *record.StoredPlan) bool {
	return stored != nil && slices.ContainsFunc(stored.Tasks, func(task record.PlanTask) bool { return task.State == record.TaskWaiting })
}

// carryVersion carries the plan of carry (pendingVersion) into started, the next change that just
// started of the issue keyed key, as versionChange carries it: with its run state
// (record.Store.CarryPlan, carried), each task whose work did not merge marked so
// (record.Store.MarkEndedUnmerged), which no join and no attester reads as an input once its steps
// passed (record.StoredPlan.JoinInputs, AttestedInputs, and the workflow core's joinInputs and
// attestedInputs), and the completion rules of the run it came from (record.Store.CarryRunRules).
// The change's own run has no row until its first phase starts, and a plan whose run has no row
// reads as one that does not attest; with the rules carried, a task carried waiting on a need that
// passed counts that need as done at the change's gate (needsDone), as the run it came from did,
// and the run's row takes the same rules at its start. A nil carry or no change started carries
// nothing.
func (e *Engine) carryVersion(ctx context.Context, tx pgx.Tx, key string, carry *versionCarry, started *record.Issue) error {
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

// tellInertAttests tells the issue's architect, in one plan-not-taken notice, each task whose
// attests list the version adds or changes over held, the version in force, where the run started
// without task attestations: that run keeps the completion rules it started with, so the lists
// select nothing in it, and only a run of the issue that starts later reads them. A run that has
// no run row yet but whose tasks already stood at an act is such a run; one that has not started is
// not, since its first step reads the version with task attestations.
func (e *Engine) tellInertAttests(ctx context.Context, tx pgx.Tx, fact intake.PlanGiven, held *record.StoredPlan) error {
	if held == nil || held.TaskAttestations {
		return nil
	}
	var changed []string
	for _, task := range fact.Plan.Tasks {
		if task.Attests == nil {
			continue
		}
		if row, ok := held.TaskOf(task.ID); ok && row.Attests != nil && sameIDs(row.Attests, task.Attests) {
			continue
		}
		changed = append(changed, task.ID)
	}
	if len(changed) == 0 {
		return nil
	}
	run, err := e.store.RunRetro(ctx, tx, fact.Issue, fact.Generation)
	if err != nil || run != nil && run.TaskAttestations {
		return err
	}
	if run == nil && !slices.ContainsFunc(held.Tasks, func(task record.PlanTask) bool { return task.Place.Started() }) {
		return nil
	}
	return e.notice(ctx, tx, fact.Issue, record.Notice{Kind: "plan-not-taken", Role: claim.RoleArchitect, Reason: fmt.Sprintf(
		"Version %d of the plan of %s names attests for %s, but its run started without task attestations: "+
			"Legion took the version, and those lists select nothing in this run, which keeps the completion rules it started with. "+
			"A run of %s that starts later reads them.",
		fact.Plan.Version, fact.Issue, strings.Join(changed, ", "), fact.Issue)})
}

// sameIDs says whether a and b hold the same ids, whatever their order.
func sameIDs(a, b []string) bool {
	return len(a) == len(b) && !slices.ContainsFunc(b, func(id string) bool { return !slices.Contains(a, id) })
}

// givenVersion is what versionRefusal read of a version it judged: the issue the record holds (nil
// for one it does not), whether the version is of the issue's own generation (recorded, false for
// a plan waiting at generation 0), the plan in force at the fact's generation (nil for none, and
// for one passedOver), and the tasks the version changes, adds or removes over it
// (plan.ChangedTasks), except a running task that changes text (plan.RunningChange), selects
// attests for its next attempt (permitsNewAttests), or defines the role of its refused start
// (definesRefusedRole). These tasks keep their steps and where they stand. It also holds whether the version is
// the one in force (taken), which planGiven writes nothing of but its giver, the version in force
// that only earlier owners gave, which planGiven deletes before it writes (passedOver, nil for
// none), whether the plan in force is a version the route did not read before the fact (unread,
// intake.HeldPlan.Reads), which compareVersion refuses before it compares anything, and the rows
// the write stores (givenRows), each step named with its agent (record.NameAgents). source is the
// source the version is stored with (givenRows): the owner's, but for an issue whose group runs
// the project's default steps (takesNoPlan), whose one version taken changes nothing but the text
// of the task default and keeps the source default, as the steps it runs are still the project's.
// released says the version waits at generation 0 for a release by the giver's tree
// (intake.PlanGiven.Adopting, releasedToFirstStep), whose first step judges its givers in that
// tree (compareVersion).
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
	readded    map[string]readdedTask
	steps      []record.PlanStep
	// derivedAttests is shared by the comparison and the write so they judge the same targets.
	derivedAttests map[string][]string
	pendingAttests []string
}

// retextsAlone says whether the version changes nothing of the plan in force but the text of its
// running tasks: a plan is in force, the version changes, adds and removes no other task, and it
// changes the text of at least one running task.
func (g givenVersion) retextsAlone() bool {
	return g.stored != nil && len(g.changed) == 0 && len(g.pendingAttests) == 0 && len(g.textOnly) > 0
}

// retakesDefault says whether the version is the version in force (taken) as an issue whose group
// runs the project's default steps (takesNoPlan) stored it from its owner: one that changed
// nothing but the text of its running task default (retextsAlone), which keeps the source default
// (givenRows). An owner's version in force, one waiting at generation 0 among them, is not.
func (g givenVersion) retakesDefault() bool {
	return g.taken && g.stored.Version.Source == record.PlanSourceDefault
}

// writesAnew says whether the version writes the steps of task anew (givenRows): each task where
// no plan is in force, and each task the version changes or adds over the plan in force. Every
// other task keeps its stored steps, with the names of their agents as they are stored.
func (g givenVersion) writesAnew(task string) bool {
	return g.stored == nil || slices.Contains(g.changed, task)
}

// versionRefusal judges fact's version, and answers what it read for the write, or the refusal.
// A generation's first plan is taken where its task has not started: an issue the daemon has not
// recorded, and one standing before its first step (beforeItsWork); each task waits at no act, and
// the opening of the gate starts the first step of its line (walk). One standing before its first
// step is refused where it leaves out a task with implementation work an earlier run left, of the
// plan that step would carry without it (firstPlanRefusal). An issue recorded with no plan
// rows whose work started ran before Legion took plans, and walks today's line to its end: its plan
// is refused. A plan given at generation 0, for an issue the route read unrecorded, of an issue the
// daemon recorded since, waits at generation 0 only while that issue stands before its first step
// with no plan rows at its own generation (waitsAtZero); once its first step took a plan, it is of
// a run that started without it, and is refused PLAN_STALE_GENERATION. A plan given at generation
// 0 for an issue the record holds in another tree, by an architect of the tree whose release would
// take it to a first step (fact.Adopting, releasedToFirstStep), waits there while the record still
// holds it outside that tree, whatever its own generation holds, and its linger is the giver's
// tree's; once the release took it, it waits as any plan given at generation 0 does.
//
// Before the first step, a former owner's plan is set aside when it can be passed over
// without omitting work. A retained plan is compared as the current plan, not as a fresh start.
// The version in force as the judgement then reads it is the one the generation runs or the first
// step will run, and a give of that very version is answered taken (taken), whoever gave it
// before: it is no later version, and nothing of it is written but its giver (addGiver). An issue
// the daemon has not recorded has no tree to judge an earlier owner by, so its plan at generation
// 0 is judged as it stands, and its first step judges the givers once the issue is recorded.
//
// A later version is compared, task by task, with the version in force as its owner gave it
// (heldPlan, plan.ChangedTasks): its stored rows, with the part, the parent and the owner of each
// task as the route read them from its document before the fact (intake.PlanGiven.Held). A give
// whose plan in force names a document and is no longer the version the route read is refused,
// naming both (intake.HeldPlanChanged), so the same registration given again is read and compared
// again. A version of another document than the one the version in force was read from is
// refused, but over version 0 of the default steps, which no document wrote, and so is a version
// below it (laterVersionRefusal). Whatever the plan's count of tasks, a task the
// version adds waits, and each task it changes or removes must wait or be stopped, but for a
// running task whose text or next attempt's attests it changes (plan.RunningChange,
// permitsNewAttests), or whose refused step's role it alone defines (definesRefusedRole).
// It refuses other changes of running and held tasks and removal of any task with implementation work (removalRefusal,
// intake.TaskWorkRemoved), runs the step a running task stands at as another agent, or moves its
// base while its merge decision stays (startedTasksMoved). Changes of tasks that are done or left
// the workflow are refused. Changing whether a task merges by itself is not a reason to refuse.
// A refusal of one task refuses the version whole, so a
// version that changes the text of one running task and the steps of another writes nothing. A plan
// given in a lingering tree is refused too, the version in force among them.
//
// Each step of a task the version writes anew (writesAnew) is named from every row of the issue as
// it stands now and from the lasting record of the names its keys held (record.NameAgents,
// Store.PlanStepsOf and Store.KeyNames), before anything is written, since the write deletes the
// steps of each task it gives: so a key keeps its name, and a step whose agent would otherwise take
// a name another agent holds, a key's from an earlier version among them, is given a name of its
// own instead (`<role>-2`, the first free number), which runs on a claim and in a session of its
// own. The effective slots are then checked for pod-volume and tmux GitHub-directory collisions.
// A task the version keeps keeps its stored steps with the names they hold; and the
// version in force given again (taken) is named and refused nothing, since nothing of it is written
// but its giver.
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
// taken. A give whose plan in force the route did not read is compared with nothing (unread), so it
// keeps its own refusal (intake.HeldPlanChanged), and given again it is judged as any give of the
// group is. An issue the daemon has not recorded has no draw yet; its plan waits at generation 0,
// and its first step passes it over where the issue's group takes none (planFirstStep).
func (e *Engine) versionRefusal(ctx context.Context, tx pgx.Tx, fact intake.PlanGiven) (givenVersion, *intake.Refusal, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil {
		return givenVersion{}, nil, err
	}
	// The route gives generation 0 to an issue it found unrecorded, or recorded in another tree
	// that the giver's release would adopt (fact.Adopting), and such a plan waits at generation 0
	// for the issue's first step; recorded is a plan of the issue's own generation. released is
	// the second kind, while the record still holds the issue outside the giver's tree: its run
	// there is a new generation, whose first step takes the newest plan its owner gave, so no plan
	// of the generation the record holds now keeps it waiting (releasedToFirstStep).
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
		return givenVersion{}, refusal, nil
	}
	if issue != nil {
		// A plan waiting for a release runs in the giver's tree, so that tree's linger is the one
		// that refuses it, and the one the refusal names, not the linger a parked tree's close armed.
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
	if refused := given.waitRefusals(fact.Plan.Tasks); len(refused) != 0 {
		return givenVersion{}, intake.PlanRefused(refused), nil
	}
	if refused, err := branchRefusals(ctx, tx, given); err != nil {
		return givenVersion{}, nil, err
	} else if len(refused) != 0 {
		return givenVersion{}, intake.PlanRefused(refused), nil
	}
	if err := e.readReaddedTasks(ctx, tx, fact, &given); err != nil {
		return givenVersion{}, nil, err
	}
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
	// The steps a task keeps are named with the rest, so the names they hold are taken for no new
	// agent, and keep the names stored on them.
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
	slots := record.AssignedPlanSlots(given.steps, claims, fact.Plan.Roles)
	if refused := plan.AssignedSlotRefusals(fact.Plan, e.cfg.Deployment, slots); len(refused) != 0 {
		return givenVersion{}, intake.PlanRefused(refused), nil
	}
	return given, nil, nil
}

// deriveAttestsFromNeeds follows the migration's walk on the incoming plan. An implementing
// need is a target and stops the walk; a non-implementing need passes it through to its needs.
func deriveAttestsFromNeeds(next plan.Plan, stored *record.StoredPlan, implements func(plan.Task) bool) map[string][]string {
	var lists map[string][]string
	for _, row := range stored.Tasks {
		if row.AttestsFromNeeds {
			if lists == nil {
				lists = make(map[string][]string)
			}
			lists[row.Task] = nil
		}
	}
	if lists == nil {
		return nil
	}
	type node struct {
		needs      []string
		implements bool
	}
	var graph map[string]node
	var seen map[string]bool
	for _, task := range next.Tasks {
		if _, derive := lists[task.ID]; !derive || task.Attests != nil {
			continue
		}
		targets := []string{}
		if len(task.Needs) != 0 {
			if graph == nil {
				graph = make(map[string]node, len(next.Tasks))
				for _, input := range next.Tasks {
					graph[input.ID] = node{needs: input.Needs, implements: implements(input)}
				}
				seen = make(map[string]bool)
			}
			var visit func(string)
			visit = func(id string) {
				if seen[id] {
					return
				}
				seen[id] = true
				input := graph[id]
				if input.implements {
					targets = append(targets, id)
					return
				}
				for _, need := range input.needs {
					visit(need)
				}
			}
			for _, need := range task.Needs {
				visit(need)
			}
			clear(seen)
			slices.Sort(targets)
		}
		lists[task.ID] = targets
	}
	return lists
}

func (g givenVersion) waitRefusals(tasks []plan.Task) []plan.Refusal {
	if len(g.derivedAttests) != 0 {
		tasks = slices.Clone(tasks)
		for i, task := range tasks {
			tasks[i].Attests, _ = attestsForVersion(task, g.derivedAttests)
		}
	}
	steps := make(map[string][]plan.WaitStep, len(g.tasks))
	for _, step := range g.steps {
		steps[step.Task] = append(steps[step.Task], plan.WaitStep{
			Step: plan.Step{Role: step.Role, Key: step.AgentKey, Together: step.Together}, Type: step.Type,
		})
	}
	return plan.SelectedWaitRefusals(tasks, func(task plan.Task) []plan.WaitStep { return steps[task.ID] }, g.waitProgress())
}

func (g givenVersion) waitProgress() map[string]plan.WaitProgress {
	if !g.recorded || g.stored == nil {
		return nil
	}
	var merging []string
	var past map[string]plan.WaitProgress
	for _, task := range g.stored.Tasks {
		if !(task.State.RunningOrHeld() || task.State.StepsPassed()) || g.writesAnew(task.Task) {
			continue
		}
		if past == nil {
			past = make(map[string]plan.WaitProgress)
			merging = g.stored.MergingTasks()
		}
		place := task.Place
		_, merges := slices.BinarySearch(merging, task.Task)
		atGate := merges && place.Kind == record.PlaceStep && place.Position == len(g.stored.Steps[task.Task]) &&
			(task.StepWait == record.StepWaitAttestation || task.StepWait == record.StepWaitVerifying)
		last := task.State.StepsPassed() || place.Kind == record.PlaceRetro || place.Kind == record.PlaceMerge || atGate
		started := last || place.Kind == record.PlaceStep && (place.Position > 1 || task.StepWait != record.StepWaitJoin)
		finished := task.State == record.TaskDone
		past[task.Task] = plan.WaitProgress{
			Started: started, ReportsThrough: max(0, place.Position-1), LastPassed: last,
			Finished: finished, Merged: finished && merges && !task.EndedUnmerged,
		}
	}
	return past
}

func attestsForVersion(task plan.Task, derived map[string][]string) (targets []string, fromNeeds bool) {
	if task.Attests != nil {
		return task.Attests, false
	}
	targets, fromNeeds = derived[task.ID]
	return targets, fromNeeds
}

// attestsForComparison ignores lists the run cannot use. A derived list is already limited to
// implementing targets. An explicit list compares against the held implementation tasks: changing
// only a stopped input's steps does not change the block of the task that names it.
func attestsForComparison(p plan.Plan, stored *record.StoredPlan, derived map[string][]string, canAttest func(plan.Task) bool) plan.Plan {
	var tasks []plan.Task
	for i, task := range p.Tasks {
		list, fromNeeds := attestsForVersion(task, derived)
		var targets []string
		if stored.TaskAttestations && len(list) != 0 && canAttest(task) {
			targets = list
			if !fromNeeds {
				if skip := slices.IndexFunc(list, func(id string) bool { return !stored.Implements(id) }); skip >= 0 {
					targets = slices.Clone(list[:skip])
					for _, id := range list[skip+1:] {
						if stored.Implements(id) {
							targets = append(targets, id)
						}
					}
				}
			}
		}
		if len(targets) == 0 {
			targets = nil
		}
		if !fromNeeds && (task.Attests == nil) == (targets == nil) && len(targets) == len(task.Attests) {
			continue
		}
		if tasks == nil {
			tasks = slices.Clone(p.Tasks)
		}
		tasks[i].Attests = targets
	}
	if tasks != nil {
		p.Tasks = tasks
	}
	return p
}

// hasListAttester prefers the attesting steps after the last implementation step. If there
// are none, earlier attesting steps still attest the list, but not the task's own work.
func hasListAttester[S any](steps []S, stepType func(S) plan.Type, attests func(S, plan.Type) bool) bool {
	for i, step := range slices.Backward(steps) {
		typ := stepType(step)
		if typ == plan.TypeImplementation {
			return slices.ContainsFunc(steps[:i], func(earlier S) bool { return attests(earlier, stepType(earlier)) })
		}
		if attests(step, typ) {
			return true
		}
	}
	return false
}

func storedHasListAttester(steps []record.PlanStep) bool {
	return hasListAttester(steps, func(step record.PlanStep) plan.Type { return step.Type },
		func(step record.PlanStep, _ plan.Type) bool { return record.AttestingStep(step) })
}

// permitsNewAttests ignores the targets for the next attempt, but not any other change protected
// by RunningChange. The stored task's current attempt keeps its own targets.
func permitsNewAttests(held, next plan.Plan, id string) bool {
	from := slices.IndexFunc(held.Tasks, func(task plan.Task) bool { return task.ID == id })
	to := slices.IndexFunc(next.Tasks, func(task plan.Task) bool { return task.ID == id })
	if from < 0 || to < 0 {
		return false
	}
	task := next.Tasks[to]
	task.Attests = held.Tasks[from].Attests
	held.Tasks, next.Tasks = held.Tasks[from:from+1], []plan.Task{task}
	return plan.RunningChange(held, next, id) == nil
}

// nameClaims is issue's stored claims by name, each with its role and the key whose agent's
// session it holds (record.NameClaimsOf), read in tx with the rows a version is named from: the
// claim of a key's name and the session it holds wait for the key whatever the rows still name, and
// a name whose claim holds another role is no name for an agent of a role (record.NameAgents).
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

// compareVersion reads into given the plan in force at fact's generation and what fact's version
// changes over it (versionRefusal's second and third paragraphs), and answers the refusal that
// comparison makes, nil for none. Before the first step that will run the version, a version in
// force that only earlier owners gave is passed over when doing so would not omit work.
// The first plan may not leave out a task with work that the first step would otherwise carry.
// A plan waiting at generation 0 is judged for the run that will take it, in the giver's tree
// if the plan waits for a release. Later versions are judged against the same version the route read.
//
// A first plan that leaves out work is refused for that work alone.
// A later version can be refused for more than one reason.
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
		return nil, nil
	}
	if given.taken = sameVersion(given.stored.Version, fact.Plan); given.taken {
		// Another giver moves a pending version's given_at forward. That can select it over a
		// later run's plan, unlike an unchanged replay by one of the version's existing givers.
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
	held := attestsForComparison(heldPlan(given.stored, fact.Held), given.stored, nil, func(task plan.Task) bool {
		return storedHasListAttester(given.stored.Steps[task.ID])
	})
	var roles map[string]plan.RoleDef
	stepType := func(step plan.Step) plan.Type {
		if roles == nil {
			roles = plan.RolesOf(fact.Plan, e.cfg.Deployment)
		}
		return roles[step.Role].Type
	}
	given.derivedAttests = deriveAttestsFromNeeds(fact.Plan, given.stored, func(task plan.Task) bool {
		return slices.ContainsFunc(plan.StepsOf(task, e.cfg.DefaultSteps), func(step plan.Step) bool {
			return stepType(step) == plan.TypeImplementation
		})
	})
	next := attestsForComparison(fact.Plan, given.stored, given.derivedAttests, func(task plan.Task) bool {
		return hasListAttester(plan.StepsOf(task, e.cfg.DefaultSteps), stepType, func(step plan.Step, typ plan.Type) bool {
			return plan.WaitStep{Step: step, Type: typ}.Attests()
		})
	})
	changed := plan.ChangedTasks(held, next) // sorted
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
		// A held task is read as a running one (record.TaskState.RunningOrHeld): it stands at its
		// place, as a running task of a held issue does.
		if !state.RunningOrHeld() && state != record.TaskPassed {
			given.changed = append(given.changed, id)
			continue
		}
		if refusal := plan.RunningChange(held, next, id); refusal != nil && !e.definesRefusedRole(fact, given.stored, task, held, next) {
			if state.RunningOrHeld() && permitsNewAttests(held, next, id) {
				given.pendingAttests = append(given.pendingAttests, id)
				continue
			}
			refused = append(refused, *refusal)
			continue
		}
		given.textOnly = append(given.textOnly, id)
	}
	if given.issue != nil {
		moved, err := e.startedTasksMoved(*given.issue, fact, *given, held, refused)
		if err != nil {
			return nil, err
		}
		refused = append(refused, moved...)
	}
	if len(refused) > 0 {
		return intake.PlanRefused(refused), nil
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
func (e *Engine) definesRefusedRole(fact intake.PlanGiven, stored *record.StoredPlan, task record.PlanTask, held, next plan.Plan) bool {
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
	next.Roles = slices.DeleteFunc(slices.Clone(next.Roles), named)
	if i := slices.IndexFunc(held.Roles, named); i >= 0 {
		next.Roles = append(next.Roles, held.Roles[i])
	}
	return plan.RunningChange(held, next, task.Task) == nil
}

// startedTasksMoved compares each running, held or passed task that refused does not name.
// The version cannot change the base of its pull request while whether it merges by itself stays
// the same, or the agent that works its current step; a new tester of its work is taken (#11666),
// while its own attests list stays as plan.RunningChange holds it. A version that changes whether
// a started task merges is taken, and the task keeps the base its pull request records. It compares
// the version as givenRows would write it, without writing it, and keeps the branch of each task
// the generation already knows.
//
// A changed task count cannot change a stored run's worker. Compare the stored logical step
// names directly, beside the pull request base, without deriving a worker from the task count.
func (e *Engine) startedTasksMoved(issue record.Issue, fact intake.PlanGiven, given givenVersion, held plan.Plan, refused []plan.Refusal) ([]plan.Refusal, error) {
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
	next := record.StoredPlan{Tasks: tasks, Steps: make(map[string][]record.PlanStep, len(tasks)), TaskAttestations: given.stored.TaskAttestations}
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

// writeVersion stores fact's version as the version in force, the rows versionRefusal built and
// named (given, givenRows): tasks the version leaves in place keep their steps and standing.
// Each other changed task takes its new steps.
// The version's role definitions replace the previous version's definitions.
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
	// A plan waiting at generation 0 cannot change a task in the binding's generation.
	if given.recorded {
		if binding := given.issue.LiveSlotBinding(); binding != nil && slices.Contains(given.changed, binding.Task) {
			if err := e.endSlotBinding(ctx, tx, given.issue); err != nil {
				return writtenVersion{}, err
			}
		}
	}
	// Before DeleteTasks and PutPlan: the end of a retro is named on its task's retro place, which
	// the task removed here no longer has once its rows go (nameRetroEnd). Each task that merged by
	// itself and merges no more under the version ends its retro beside its merge.
	if given.recorded && given.stored != nil {
		next := plan.MergingOf(fact.Plan, e.cfg.Deployment)
		for _, merging := range given.stored.MergingTasks() {
			if slices.Contains(next, merging) {
				continue
			}
			key := record.TaskRetroKey{Issue: given.issue.Key, Generation: given.issue.Generation, Task: merging}
			if err := e.endRetroBesideMerge(ctx, tx, *given.issue, key, record.RetroEndMergeMoved); err != nil {
				return writtenVersion{}, err
			}
		}
	}
	if len(removed) > 0 {
		prs, err := e.store.TaskPullRequestRows(ctx, tx, fact.Issue)
		if err != nil {
			return writtenVersion{}, err
		}
		if err := rememberRemovedTasks(ctx, tx, fact, given.stored, removed, prs); err != nil {
			return writtenVersion{}, err
		}
		if err := e.store.DeleteTasks(ctx, tx, fact.Issue, fact.Generation, removed); err != nil {
			return writtenVersion{}, err
		}
	}
	if err := e.store.PutPlan(ctx, tx, version, tasks, steps); err != nil {
		return writtenVersion{}, err
	}
	for _, task := range tasks {
		readded, ok := given.readded[task.Task]
		if !ok {
			continue
		}
		refs := make(map[string]record.ReaddedRef, len(readded.refs))
		for branch, read := range readded.refs {
			refs[branch] = read.ReaddedRef
			if len(read.RetiredPulls) != 0 {
				if err := record.RetireTaskRefPullRequests(ctx, tx, fact.Issue, read.Repository, read.RetiredPulls); err != nil {
					return writtenVersion{}, err
				}
			}
		}
		if err := record.KeepReaddedRefs(ctx, tx, fact.Issue, fact.Generation, task.Task, refs); err != nil {
			return writtenVersion{}, err
		}
		if err := e.noticeReaddedTask(ctx, tx, &fact, task.Task, readded); err != nil {
			return writtenVersion{}, err
		}
	}
	if err := e.store.PutPlanRoles(ctx, tx, fact.Issue, fact.Generation, fact.Plan.Version, roleRows(fact)); err != nil {
		return writtenVersion{}, err
	}
	e.logOnCommit(ctx, "workflow: an owner's plan is taken", "issue", fact.Issue, "generation", fact.Generation, "version", fact.Plan.Version,
		"document", fact.Plan.ArtifactID, "given_by", fact.GivenBy, "changed", given.changed, "text_only", given.textOnly)
	return written, nil
}

// afterVersion is what a version written on a recorded issue starts, whatever the plan's count of
// tasks. A version taken after the work started writes the run's plan node again, whole, with each
// task the version holds (planNode), before any task of it starts: the start wrote it at the
// version then in force, and the node names the plan the run walks now. A version taken before the
// work starts writes none, since the start writes the version in force. Each stop the version ends
// (stopsEnded) ends on the task read for it: where the work started, which the place of a task of
// the version before says (record.TaskPlace.Started), the task starts again at its first step where
// its needs are done, or waits for them (startAtFirstStep), and its worker is told which version
// did it; before the work starts it waits for its first step, as a task never stopped does
// (waitForFirstStep). Then, once the work started, each task whose needs are done starts
// (startReady), in the version's transaction: a task the version adds, and a task left waiting
// whose needs the version made done.
// Before the work starts nothing starts: the gate's opening starts each task whose needs are done
// (gateOpened). A running task whose text alone the version changes goes on where it stands, and
// nothing is written or sent for it: every start of it composed after the version reads the text
// from the plan in force (standingPart), and every start task sent for it after the version, a
// stored one among them, takes the text of its own task at its send (supervise's Deps.TaskText,
// SentTask). Each other running task the version leaves as it was goes on as it stood too. Then,
// once the work started, each refused start whose role has a listed model in the new version
// can start on its original obligation (CoreEvents.HandBack). Last, the workflow core rechecks the
// issue's merges on the plan the version left (recheckMerges, S5 INFRA-3570): a version that
// cancels the last unfinished task, every other selected task done with its merge taken, leaves no
// task to take the issue's last merge, so the core's issue-final decision enters the issue into
// verifying there, or holds it where a link or the boot holds the close, and the engine judges
// neither.
// A version over an issue out of the workflow short of done (record.InWorkflow: its status moved to
// backlog or its label removed) is taken and starts nothing, no stop ended and no ready task, until
// the issue is back in work, as the owner's stop rule says: the start of the run that takes it back
// in reads the plan in force then. A version over a closed issue, its own state done, takes it back
// into its work as the release before did: each task whose needs are done starts (startReady), so
// the end of the retro beside its merge that the version made (writeVersion) stops nothing of it
// (finishRetroAfterClose).
// While a task of the issue verifies (verifies, CoreEvents.TaskVerifies: the task the issue's
// verifying stands over, while its close waits), the version is taken and starts nothing either, no
// stop ended and no ready task: a task it started would run at the generation whose work ended,
// and its join would read a done need at the head that change left. A kept version request stands
// so (versionChange); the change the judge opens carries the plan then in force (pendingVersion,
// carryVersion), so this version's text joins it.
func (e *Engine) afterVersion(ctx context.Context, tx pgx.Tx, fact intake.PlanGiven, given givenVersion, written writtenVersion, verifies bool) error {
	issue := *given.issue
	if !record.InWorkflow(issue) && issue.OwnState != record.IssueDone {
		e.logOnCommit(ctx, "workflow: a version of an issue out of the workflow starts nothing", "issue", issue.Key,
			"generation", issue.Generation, "version", fact.Plan.Version, "phase", issue.Phase, "status", issue.Status)
		return nil
	}
	if verifies {
		e.logOnCommit(ctx, "workflow: a version of an issue whose task verifies starts nothing", "issue", issue.Key,
			"generation", issue.Generation, "version", fact.Plan.Version)
		return nil
	}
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
	if err := e.coreEvents.HandBack(ctx, tx, issue.Key); err != nil {
		return err
	}
	if now, err = e.store.Issue(ctx, tx, issue.Key); err != nil || now == nil {
		return err
	}
	_, err = e.recheckMerges(ctx, tx, *now, nil, fmt.Sprintf("the owner gave version %d of the plan", fact.Plan.Version))
	return err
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
// the issue's own branch (record.StoredPlan.AssignedTaskOfBranch): the task of a plan of
// one task, which takes that branch at its start and keeps it when a later version adds tasks.
// A task whose own task stored no longer holds keeps the text its step was composed with, and so
// does a task that holds no owner's part (HoldsTaskText): the task of an issue with no plan rows,
// of the merge, an operator's own.
func SentTask(held, task string, stored *record.StoredPlan) string {
	if task == "" {
		key := stored.Version.Issue
		task, _ = stored.AssignedTaskOfBranch(key, claim.IssueBranch(key))
	}
	own, ok := stored.TaskOf(task)
	if !ok {
		return held
	}
	return WithTaskText(held, own.BlockText)
}

// endedStop is a stop a version ends: the task of the version it ends on, and the stopped tasks of
// the version before that it ends, which the task's worker is told.
type endedStop struct {
	task    string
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

// waitsAtZero says whether a plan given at generation 0 for issue, which the daemon recorded, still
// waits there for the issue's next first step. An issue the route read unrecorded waits while it
// stands before that step (beforeItsWork), and its generation has no plan or only a plan from
// earlier owners. Acceptance of a waiting version is separate from whether it can replace a
// plan that holds work. A child parked at done waits there for a re-entry at its first step
// (record.ReentersAtFirstStep), which opens a new generation.
// versionRefusal reads the group only after this judgement, so a plan given at generation 0 for an
// issue whose group takes none is answered PLAN_STALE_GENERATION once its run went on, and
// PLAN_NOT_TAKEN while it still waits.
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
// compared with (plan.ChangedTasks): each task's block as its row stores it (record.PlanTask.Block),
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

// givenRows is the rows of fact's version, given at now, as versionRefusal read it (given): stored
// with given.source, over given.stored, the plan in force (nil for none), of which given.changed
// are the tasks it changes, adds or removes. The version records the tasks it adds over that plan
// (addedTasks), which register_plan answers. Each task takes the version's block, and a task new
// to the generation waits at no act (PutPlan keeps where a task the generation holds stands). A
// task the version leaves as it was keeps its stored steps; any other task takes the steps its
// block names (StepsOf), or, for a block that names none, defaults, the project's default steps
// (Config.DefaultSteps), each with the type its role has among the roles of d, the engine's
// deployment, and of the version (plan.RolesOf, planSteps).
func givenRows(fact intake.PlanGiven, given givenVersion, defaults []plan.Step, d plan.Deployment, now time.Time) (record.PlanVersion, []record.PlanTask, []record.PlanStep) {
	version := record.PlanVersion{Issue: fact.Issue, Generation: fact.Generation, Version: fact.Plan.Version, ArtifactID: fact.Plan.ArtifactID,
		Source: given.source, GivenBy: fact.GivenBy, GivenAt: now, Added: addedTasks(given.stored, fact.Plan)}
	roles := plan.RolesOf(fact.Plan, d)
	var tasks []record.PlanTask
	var steps []record.PlanStep
	for _, task := range fact.Plan.Tasks {
		attests, fromNeeds := attestsForVersion(task, given.derivedAttests)
		tasks = append(tasks, record.PlanTask{Issue: fact.Issue, Generation: fact.Generation, Task: task.ID, PlanVersion: fact.Plan.Version,
			BlockText: task.Text, Needs: task.Needs, Attests: attests, AttestsFromNeeds: fromNeeds, Merges: task.Merges,
			StepsByDefault: !task.NamesSteps() && task.Owner == "", State: record.TaskWaiting})
		if !given.writesAnew(task.ID) {
			steps = append(steps, given.stored.Steps[task.ID]...)
			continue
		}
		steps = append(steps, planSteps(roles, fact.Issue, fact.Generation, task.ID, plan.StepsOf(task, defaults))...)
	}
	return version, tasks, steps
}

// addedTasks is the id of each task of next that stored, the plan in force, does not hold, in
// next's order: every task of next where stored is nil, a generation's first version, and [] for a
// version that adds none, never nil. A task next changes or keeps is not added, and a task it
// removes is in no list.
func addedTasks(stored *record.StoredPlan, next plan.Plan) []string {
	added := []string{}
	for _, task := range next.Tasks {
		if _, held := stored.TaskOf(task.ID); !held {
			added = append(added, task.ID)
		}
	}
	return added
}

// roleRows is the rows of the roles fact's version defines (plan_roles), one for each role block,
// each of the version's issue, generation and number, which a launch of the role reads its prompt
// and its model from.
func roleRows(fact intake.PlanGiven) []record.PlanRole {
	roles := make([]record.PlanRole, len(fact.Plan.Roles))
	for i, role := range fact.Plan.Roles {
		roles[i] = record.PlanRole{Issue: fact.Issue, Generation: fact.Generation, Role: role.Name, PlanVersion: fact.Plan.Version,
			Type: role.Type, Model: role.Model, Prompt: role.Prompt}
	}
	return roles
}
