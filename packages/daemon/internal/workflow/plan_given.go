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
// refused while its task ran is taken when given again after stop_task, the owner's plan given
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
	// Rows that name no task the verifying stands over (a release before the name, or an older
	// daemon after its migration) read it over the plan's sink, which the write below can move: the
	// task is named first, while the sink still reads it.
	if given.issue != nil && given.issue.OwnState == record.IssueVerifying {
		if err := e.coreEvents.NameVerifyingTask(ctx, tx, fact.Issue); err != nil {
			return intake.Result{}, err
		}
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

// givenVersion is what versionRefusal read of a version it judged: the issue the record holds (nil
// for one it does not), whether the version is of the issue's own generation (recorded, false for
// a plan waiting at generation 0), the plan in force at the fact's generation (nil for none, and
// for one passedOver), and the tasks the version changes, adds or removes over it
// (plan.ChangedTasks), but a running task whose text alone it changes (plan.RunningChange), or the
// definition of the role of the step whose start the engine refused (definesRefusedRole), which
// keeps its steps and where it stands, as a task the version leaves as it was does. Those running
// tasks are textOnly, which the log of the version names. It also holds whether the version is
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
// unattested is each task compareVersion refuses because no step attests its work, and warned each
// such task the version in force holds unchanged, which planGiven logs once the version is taken
// (warnUnattested).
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

// writesAnew says whether the version writes the steps of task anew (givenRows): each task where
// no plan is in force, and each task the version changes or adds over the plan in force. Every
// other task keeps its stored steps, with the names of their agents as they are stored.
func (g givenVersion) writesAnew(task string) bool {
	return g.stored == nil || slices.Contains(g.changed, task)
}

// versionRefusal judges fact's version, and answers what it read for the write, or the refusal.
// A generation's first plan is taken where its task has not started: an issue the daemon has not
// recorded, and one standing before its first step (beforeItsWork); each task waits at no act, and
// the opening of the gate starts the first step of its line (walk). An issue recorded with no plan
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
// (heldPlan, plan.ChangedTasks): its stored rows, with the part, the parent and the owner of each
// task as the route read them from its document before the fact (intake.PlanGiven.Held). A give
// whose plan in force names a document and is no longer the version the route read is refused,
// naming both (intake.HeldPlanChanged), so the same registration given again is read and compared
// again. A version of another document than the one the version in force was read from is
// refused, but over version 0 of the default steps, which no document wrote, and so is a version
// below it (laterVersionRefusal). Whatever the plan's count of tasks, a task the
// version adds waits, and each task it changes or removes must wait or be stopped, but for a
// running task whose text alone it changes, which it takes (plan.RunningChange), and a running task
// whose refused step's role it alone defines (definesRefusedRole): every other change
// of a running task, a held one among them, is refused, one reason for each, and so is a version
// that moves the merge away from a running task (mergeMovedFromRunning), one that moves a running
// task's base or runs the step it stands at as another agent (startedTasksMoved), and any change of
// a task that is done or left the workflow. A refusal of one task refuses the version whole, so a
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
// A task the version keeps keeps its stored steps with the names they hold, so a version that
// changes only the text of a running task is taken, unless no step attests that task; and the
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
			given.source = record.PlanSourceDefault
		}
	}
	if refusal != nil {
		e.refusedUnattested(ctx, fact, given.unattested)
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
	waitSteps := make(map[string][]plan.WaitStep, len(given.tasks))
	for _, step := range given.steps {
		waitSteps[step.Task] = append(waitSteps[step.Task], plan.WaitStep{
			Step: plan.Step{Role: step.Role, Key: step.AgentKey, Together: step.Together}, Type: step.Type,
		})
	}
	if refused := plan.SelectedWaitRefusals(fact.Plan.Tasks, func(task plan.Task) []plan.WaitStep { return waitSteps[task.ID] }); len(refused) != 0 {
		return givenVersion{}, intake.PlanRefused(refused), nil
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
	slots := record.AssignedPlanSlots(ctx, given.steps, claims, e.cfg.Deployment, fact.Plan.Roles)
	if refused := plan.AssignedSlotRefusals(fact.Plan, e.cfg.Deployment, slots); len(refused) != 0 {
		return givenVersion{}, intake.PlanRefused(refused), nil
	}
	return given, nil, nil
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
func (e *Engine) compareVersion(ctx context.Context, tx pgx.Tx, fact intake.PlanGiven, given *givenVersion) (*intake.Refusal, error) {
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
	changed := plan.ChangedTasks(held, fact.Plan) // sorted
	var running []plan.Refusal
	for _, id := range changed {
		task, ok := given.stored.TaskOf(id)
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
		if !state.RunningOrHeld() && state != record.TaskPassed {
			given.changed = append(given.changed, id)
			continue
		}
		if refusal := plan.RunningChange(held, fact.Plan, id); refusal != nil && !e.definesRefusedRole(fact, given.stored, task, held) {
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
		if _, found := slices.BinarySearch(changed, task); !found || slices.Contains(given.textOnly, task) {
			kept[task] = types
		}
	}
	unattested, warned := plan.UnattestedSince(fact.Plan, held, e.cfg.Deployment, stored, kept)
	given.warned = warned
	running = append(running, mergeMovedFromRunning(given.stored, fact.Plan, running)...)
	running = append(running, mergeMovedToPassed(given.stored, fact.Plan, running)...)
	if given.issue != nil {
		moved, err := e.startedTasksMoved(*given.issue, fact, *given, running)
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
	one := stored.MergingTasks()
	if len(one) != 1 || slices.ContainsFunc(refused, func(reason plan.Refusal) bool { return reason.Task == one[0] }) {
		return nil
	}
	merging := one[0]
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
	if merging := stored.MergingTasks(); slices.Contains(merging, sinks[0]) {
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
// named (given, givenRows): each unchanged task and each running task whose text alone changes
// keeps its steps and standing. Each other changed task takes its new steps. Removed tasks lose
// their rows and working copies, and their open pull requests close. A version that moves the
// merge away from the task that merges, by removing it or by making another task need it, takes
// that task out of its merge, so the open retro beside the merge ends first, stopped by the move of
// the merge (endRetroBesideMerge, record.RetroEndMergeMoved): its run ends at the fact's settle, and
// no retro stays open under a task that no longer merges. Where that issue is out of the workflow,
// the version takes it back into its work in the same fact (afterVersion's startReady), so that end
// stops nothing of the issue (finishRetroAfterClose).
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
	// Only a version of the issue's own generation changes a task its live slot binding names: a
	// plan waiting at generation 0 is no task of the generation the binding is of.
	if given.recorded {
		if binding := given.issue.LiveSlotBinding(); binding != nil &&
			(slices.Contains(given.changed, binding.Task) || slices.Contains(removed, binding.Task)) {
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
		if given.recorded {
			if err := e.closeRemovedPullRequests(ctx, tx, fact, removed); err != nil {
				return writtenVersion{}, err
			}
			if err := e.removeTaskCopies(ctx, tx, fact, given.stored, removed); err != nil {
				return writtenVersion{}, err
			}
		}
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

// closeRemovedPullRequests deletes the row of the pull request of each task of fact's issue that
// fact's version removes (removed), and queues the close of each such pull request that is open,
// one row for each (record.TaskPullRequestsClose), with the comment `Task <id> was removed from
// the plan.`, in the version's transaction: GitHub keeps a pull request open until someone closes
// it. A row's task is read from its branch against the plan in force (record.PullRequest.Task), so
// the rows are read before the removed tasks go (DeleteTasks). A row left behind would be no
// task's, and one on the issue's own branch would read as the pull request of a task that waits
// with no branch of its own (record.StoredPlan.TaskOfBranch), and as the issue's merge where that
// task merges; so a closed or merged row goes too. A task a later version adds back starts on a
// branch of its own (record.Store.AssignTaskBranch), and no fact of the closed pull request finds
// a row.
//
// One pull request is kept as it is: the one on the issue's own branch, where the version holds
// one task alone and the generation gave each of its branch names to the one task of a plan of one
// (record.Store.GaveBranchesToOneTask). That task takes the issue's own branch at its start
// (AssignTaskBranch): it is the task a later version of a plan of one gives in place of its
// stopped task, which goes on on the issue's branch and its pull request, as the task before it
// did.
//
// It runs for a version of the issue's own generation alone (givenVersion.recorded): a row's task
// is read at that generation, and a plan waiting at generation 0 has no task that started.
func (e *Engine) closeRemovedPullRequests(ctx context.Context, tx pgx.Tx, fact intake.PlanGiven, removed []string) error {
	prs, err := e.store.TaskPullRequestRows(ctx, tx, fact.Issue)
	if err != nil {
		return err
	}
	for _, pr := range prs {
		if !slices.Contains(removed, pr.Task) {
			continue
		}
		if pr.Branch == claim.IssueBranch(fact.Issue) && len(fact.Plan.Tasks) == 1 {
			goesOn, err := e.store.GaveBranchesToOneTask(ctx, tx, fact.Issue, fact.Generation)
			if err != nil {
				return err
			}
			if goesOn {
				e.logOnCommit(ctx, "workflow: the pull request of the plan's one task stays with the task the version gives in its place",
					"issue", fact.Issue, "task", pr.Task, "pullRequest", pr.Number, "branch", pr.Branch, "version", fact.Plan.Version)
				continue
			}
		}
		if pr.State == record.PullRequestOpen {
			if err := e.enqueue(ctx, tx, fact.Issue, record.TaskPullRequestsClose{Generation: fact.Generation, Numbers: []int{pr.Number},
				Comment: fmt.Sprintf("Task %s was removed from the plan.", pr.Task)}); err != nil {
				return err
			}
		}
		if err := e.store.DeleteBranchPullRequests(ctx, tx, fact.Issue, pr.Branch); err != nil {
			return err
		}
		e.logOnCommit(ctx, "workflow: the pull request of a task the plan removed is deleted from the record, and closed where it was open",
			"issue", fact.Issue, "task", pr.Task, "pullRequest", pr.Number, "branch", pr.Branch, "state", pr.State, "version", fact.Plan.Version)
	}
	return nil
}

// removeTaskCopies queues the removal of the working copy of each task of fact's issue that fact's
// version removes (removed), one row for each (record.TaskCopyRemove), in the version's
// transaction: the deletion of the task's rows (DeleteTasks) leaves the jj workspace on its branch
// beside the issue's own working copy, and nothing else removes it before the issue's own removal
// at its linger's expiry (the daemon's removeWorkspace). The branch is read from stored, the plan
// in force, before the tasks go. A task that never started holds no branch and has no working
// copy, and the task that holds the issue's own branch (record.PlanTask.BranchOf) works in the
// issue's own working copy, which goes only with the issue: neither queues a row, so a plan of one
// task queues none. A task a later version adds back takes a branch of its own
// (record.Store.AssignTaskBranch), so no removal reaches its working copy. It runs for a version of
// the issue's own generation alone (givenVersion.recorded), as the close of a removed task's pull
// request does.
func (e *Engine) removeTaskCopies(ctx context.Context, tx pgx.Tx, fact intake.PlanGiven, stored *record.StoredPlan, removed []string) error {
	for _, task := range stored.Tasks {
		branch := task.BranchOf(fact.Issue)
		if !slices.Contains(removed, task.Task) || branch == claim.IssueBranch(fact.Issue) {
			continue
		}
		if err := e.enqueue(ctx, tx, fact.Issue, record.TaskCopyRemove{Task: task.Task, Branch: branch}); err != nil {
			return err
		}
		e.logOnCommit(ctx, "workflow: the working copy of a task the plan removed is queued for removal",
			"issue", fact.Issue, "task", task.Task, "branch", branch, "version", fact.Plan.Version)
	}
	return nil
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
// SentTask). Each other running task the version leaves as it was goes on as it stood too. Last,
// once the work started, each start of a step that the engine refused because the deployment no
// longer defined its role or model, and that the core still owes, starts where the version defines
// that role so the step can start (definesRefusedRole, CoreEvents.HandBack), once, on the refused
// start's own obligation.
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
// stands before that step (beforeItsWork), and its generation holds no plan the step keeps — none,
// or only one earlier owners gave (record.GivenByEarlierOwners), which the step passes over
// (passOverEarlierOwners) — so the step takes the newest plan its owner gave, or passes it over
// too for an issue whose group takes none (planFirstStep). Once a plan of the generation is the
// one its run walks, the default steps the step wrote or a plan of its owner's, the run went on
// without the one given at generation 0. A child parked at done waits for the run its next todo
// starts where that todo runs it again at a first step (record.ReentersAtFirstStep): that run is
// a new generation, whose first step takes the newest plan its owner gave, whatever the parked
// generation holds.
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
