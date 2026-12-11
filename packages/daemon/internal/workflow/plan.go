package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/experiment"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// planRecordNamespace is the namespace of every plan record's id.
var planRecordNamespace = uuid.NewSHA1(uuid.NameSpaceOID, []byte("legion-plan-record"))

// PlanID is the id of the plan one run of an issue carries out: a version 5 uuid of the issue and
// its run (record.Issue.Generation), so a write of the plan sent again lands on the same plan and
// the next run writes a plan of its own.
func PlanID(issue string, generation uint64) string {
	return uuid.NewSHA1(planRecordNamespace, []byte(fmt.Sprintf("%s/%d", issue, generation))).String()
}

// planNode is the plan node of issue's run: the plan w walks, as Dispatch records it under
// the run's one id (PlanID). Its source is the version in force's (record.PlanVersion.Source):
// owner, with the document and the version of it Legion took, or default, the project's default
// steps, with neither. Its task is the run's one task, with its steps in order, each a role or
// `role:key` (plan.Step.String), and the tasks it needs, each by the id register_plan resolved
// (record.PlanTask.Needs), [] where it needs none: the one record of the needs that Dispatch
// serves. The node is written at the start of the work and again, whole, at each later version
// Legion takes (planGiven): Dispatch replaces all four fields for a version above the one it
// holds. Both read w with its plan rows: the start's first step writes them (planFirstStep), and a
// version taken is one. A run with no plan rows walks today's line, so its node is the task
// default of today's steps (record.TodaysSteps), which needs none: a hand-over's carry of an orphan
// that ran before plans (WritePlan).
func planNode(issue record.Issue, w Walk) record.PlanRecord {
	node := record.PlanRecord{ID: PlanID(issue.Key, issue.Generation), Generation: issue.Generation, Source: record.PlanSourceDefault}
	needs := append([]string{}, w.Needs...)
	if w.Version.Source == record.PlanSourceOwner {
		node.Source, node.PlanDocument = record.PlanSourceOwner, &record.PlanDocument{ArtifactID: w.Version.ArtifactID, Version: w.Version.Version}
	}
	node.Tasks = []record.PlanRecordTask{{ID: w.Task, Steps: plan.Words(record.NamedSteps(w.Steps)), Needs: &needs}}
	return node
}

// passOverEarlierOwners deletes each plan of issue that only earlier owners gave, before its first
// step reads its plan, so the walk never takes one, and answers the versions it passed over: the
// version in force of each generation of which no giver is an architect of the issue's tree now
// (record.PlansOfEarlierOwners, record.GivenByEarlierOwners), judged through the engine's store,
// the one a give of a plan before this step judges through too (versionRefusal), so the two read
// one tree. The rows go in this transaction, so the next first step finds none. An issue with no
// plan rows, or only its owners', is read and nothing is written.
func (e *Engine) passOverEarlierOwners(ctx context.Context, tx pgx.Tx, issue record.Issue) ([]record.PlanVersion, error) {
	earlier, err := record.PlansOfEarlierOwners(ctx, e.store, tx, issue)
	if err != nil {
		return nil, err
	}
	for _, version := range earlier {
		if err := e.store.DeletePlan(ctx, tx, issue.Key, version.Generation); err != nil {
			return nil, err
		}
	}
	return earlier, nil
}

// groupOf is the group of issue: the row of its experiment assignments that says how it is done
// (experiment.GroupOf), or the zero row, an issue of no group. The row was written at the issue's
// draw, once, so the group is the one the issue was drawn into whatever the project's file says
// now, and no reader of the workflow asks that file for it.
func (e *Engine) groupOf(ctx context.Context, tx pgx.Tx, issue string) (record.Assignment, error) {
	rows, err := e.store.AssignmentsFor(ctx, tx, []string{issue})
	if err != nil {
		return record.Assignment{}, err
	}
	return experiment.GroupOf(rows[issue]), nil
}

// takesNoPlan is whether an issue of group takes no plan its owner gives: the groups default and
// owner-alone run the steps Legion writes for them (stepsByDefault), and an owner's plan given for
// such an issue changes only the text of the running default task. The first step's settlement
// (planFirstStep), the give of a plan (plan_given.go), a task's stop (plan_stop.go) and
// admission's prediction of the first phase (FirstSteps) all read it.
func takesNoPlan(group record.Assignment) bool {
	word := config.PlanGroup(group.Plan)
	return word == config.PlanGroupDefault || word == config.PlanGroupOwnerAlone
}

// stepsByDefault is the steps Legion writes for an issue of group whose run takes no plan, and the
// text of their task's block: the owner-alone group's one step (plan.OwnerAloneSteps), else
// defaults, the project's default steps. It reads the group the issue was drawn into, never the
// experiments the project's file declares now.
func stepsByDefault(defaults []plan.Step, group record.Assignment) ([]plan.Step, string) {
	if config.PlanGroup(group.Plan) == config.PlanGroupOwnerAlone {
		return plan.OwnerAloneSteps, "The owner does the whole issue itself, in one step."
	}
	return defaults, "The project's default steps."
}

// stepsByDefault is stepsByDefault over the engine's project's default steps.
func (e *Engine) stepsByDefault(group record.Assignment) ([]plan.Step, string) {
	return stepsByDefault(e.cfg.DefaultSteps, group)
}

// FirstSteps is how the line predicts where the first step of an issue's run starts
// (record.ReadFirstPhases) under this engine: by the rules its first step's settlement takes them by
// (FirstStepsOf over the project's default steps). The admission pass and the engine's own reads of
// the line read it from the engine.
func (e *Engine) FirstSteps() record.FirstSteps {
	return FirstStepsOf(e.cfg.DefaultSteps)
}

// FirstStepsOf is the prediction of where the first step of an issue's run starts
// (record.FirstSteps) for a project whose default steps are defaults: an issue of a group that takes
// no plan (takesNoPlan) runs the steps Legion writes for its group (stepsByDefault), each read of
// the group the issue was drawn into (experiment.GroupOf). A reader of the line that runs no engine,
// the daemon's state route and its controller tick, builds it from the project's configuration.
func FirstStepsOf(defaults []plan.Step) record.FirstSteps {
	return record.FirstSteps{
		Defaults: func(assignments []record.Assignment) []plan.Step {
			steps, _ := stepsByDefault(defaults, experiment.GroupOf(assignments))
			return steps
		},
		TakesNoPlan: func(assignments []record.Assignment) bool { return takesNoPlan(experiment.GroupOf(assignments)) },
	}
}

// planFirstStep settles the plan the first step of issue's run walks, in the transaction that
// starts it (gateOpened) and before the start reads it, so each run that starts its work in this
// release has plan rows. A plan an earlier owner gave is passed over first
// (passOverEarlierOwners), so nothing below carries one. The plan the run then takes is the one
// record.ReadFirstPlan reads: its generation's own rows, the owner's own or a hand-over's carried
// plan, or else the newest plan its owner gave, of any generation, generation 0 among them, which
// holds a plan given before the daemon recorded the issue (record.OwnersNewestPlan), carried from
// its start (CarryPlan without carried): each task waits at no act, and the gate's opening starts
// each task whose needs are done at the first step of its line (startReady). Where the owner gave
// none, the run takes the steps Legion writes for its group (defaultRows, stepsByDefault). Nothing
// is passed over in silence, and the plan the run takes is the one the telling names
// (tellPassedOver). Each task takes its branch in the transaction that moves it into its first step
// (startReady, startTaskCopy), whatever the plan's count of tasks.
//
// An issue whose group takes no plan (groupOf, takesNoPlan) takes the steps Legion writes for its
// group: the project's default steps, or the owner-alone group's one step. The owner's plans are
// passed over too (passOverOwners), and the one notice that tells what it passed over names the
// group (tellNotTaken).
func (e *Engine) planFirstStep(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	group, err := e.groupOf(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	earlier, err := e.passOverEarlierOwners(ctx, tx, issue)
	if err != nil {
		return err
	}
	stored, err := record.ReadFirstPlan(ctx, e.store, tx, issue, takesNoPlan(group))
	if err != nil {
		return err
	}
	if takesNoPlan(group) {
		owners, stored, err := e.passOverOwners(ctx, tx, issue, stored)
		if err != nil {
			return err
		}
		// The group's one notice tells the earlier owners' versions with its owner's, so the plans of
		// earlier owners go to tellNotTaken and none to tellPassedOver, whose text offers register_plan.
		if err := e.takeFirstPlan(ctx, tx, issue, group, stored, nil); err != nil {
			return err
		}
		return e.tellNotTaken(ctx, tx, issue, group, append(earlier, owners...))
	}
	return e.takeFirstPlan(ctx, tx, issue, group, stored, earlier)
}

// takeFirstPlan writes stored, the plan the first step of issue's run walks, at the run's
// generation, and tells what passed over earlier (tellPassedOver): the project's default steps for
// none (defaultRows), a plan of another generation carried from its start (CarryPlan without
// carried), and the generation's own rows kept as they are. It gives no task its branch: each task
// takes its own at its start (startTaskCopy). planFirstStep and the stop of a task before that step
// (taskStopped) take the first plan through it.
func (e *Engine) takeFirstPlan(ctx context.Context, tx pgx.Tx, issue record.Issue, group record.Assignment, stored *record.StoredPlan, earlier []record.PlanVersion) error {
	switch {
	case stored == nil:
		earlierSteps, err := e.store.PlanStepsOf(ctx, tx, issue.Key)
		if err != nil {
			return err
		}
		held, err := e.store.KeyNames(ctx, tx, issue.Key)
		if err != nil {
			return err
		}
		claims, err := e.nameClaims(ctx, tx, issue)
		if err != nil {
			return err
		}
		version, tasks, steps := e.defaultRows(issue, group, earlierSteps, held, claims)
		if err := e.store.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		stored = &record.StoredPlan{Version: version, Tasks: tasks}
	case stored.Version.Generation != issue.Generation:
		if err := e.store.CarryPlan(ctx, tx, issue.Key, stored.Version.Generation, issue.Generation, false); err != nil {
			return err
		}
	}
	return e.tellPassedOver(ctx, tx, issue, earlier, stored.Version)
}

// passOverOwners deletes every plan of issue's owner that its first step could take, for an issue
// whose group runs the project's default steps, and answers the versions it passed over, in the
// order they were given, and the plan of the run's generation that stands after it (stored, as the
// caller read it): the owner's plan in force at each generation (record.PlansOfOwners), the
// run's own, generation 0, which holds a plan given before the daemon recorded and drew the issue,
// and each copy a carry wrote to a later generation. A run that passed over the newest alone would
// leave the copies before it to the next run's first step, which would tell the same version again.
// A plan of the run's generation that no owner gave, a hand-over's carried default, stands. The
// rows go in this transaction.
func (e *Engine) passOverOwners(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan) ([]record.PlanVersion, *record.StoredPlan, error) {
	passed, err := record.PlansOfOwners(ctx, e.store, tx, issue)
	if err != nil {
		return nil, nil, err
	}
	for _, version := range passed {
		if err := e.store.DeletePlan(ctx, tx, issue.Key, version.Generation); err != nil {
			return nil, nil, err
		}
		if stored != nil && version.Generation == stored.Version.Generation {
			stored = nil
		}
	}
	return passed, stored, nil
}

// defaultRows is the plan of issue's run whose owner gave none, or whose experiment's group takes
// no plan from its owner (passOverOwners): version 0 of the source default, given now, with no
// document and no giver, and one task, default, waiting at no act. Its persisted
// assignment selects the steps. Their names come from earlier plan_steps rows
// and held, the lasting record of the names its keys
// held (record.NameAgents), so a step keeps the name its place had and a name a key held stays
// that key's, even after the rows of the key's plan went (an earlier owner's plan, or an owner's
// plan the group passed over, at this first step, among them). The default steps cannot be refused
// as an owner's version is: an agent whose name a key holds is given a name of its own instead, the
// role with the first free number (record.NameAgents). Each start runs its step on the claim the
// step runs as (record.StepRunClaim), which the design news follows
// (record.RunningStep.RunsAsAgent). On an issue whose plans name no key, each
// step is named for its role.
func (e *Engine) defaultRows(issue record.Issue, group record.Assignment, earlier []record.PlanStep, held []record.KeyName, claims record.NameClaims) (record.PlanVersion, []record.PlanTask, []record.PlanStep) {
	defaults, text := e.stepsByDefault(group)
	version := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Source: record.PlanSourceDefault, GivenAt: e.now()}
	task := record.PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: defaultTask, BlockText: text,
		StepsByDefault: true, State: record.TaskWaiting}
	steps := record.NameAgents(earlier, held, claims, planSteps(e.cfg.Deployment.Roles, issue.Key, issue.Generation, defaultTask, defaults))
	return version, []record.PlanTask{task}, steps
}

// planSteps is steps as the rows of the steps of task of issue's plan at generation: each at its
// place from 1, with its agent key and the type its role has in roles, the roles the plan's steps
// can name as plan.RolesOf answers them over the engine's deployment (Config.Deployment): Legion's,
// the deployment's and the plan's own, so a role the deployment or the plan defines is stored with
// its own type. It is the one writer of a stored step's type, which the step record names and the
// return of a failed step, the count of a review round and the commit of a review step read.
func planSteps(roles map[string]plan.RoleDef, issue string, generation uint64, task string, steps []plan.Step) []record.PlanStep {
	rows := make([]record.PlanStep, len(steps))
	for i, step := range steps {
		rows[i] = record.PlanStep{Issue: issue, Generation: generation, Task: task, Position: i + 1, Role: step.Role,
			Type: roles[step.Role].Type, AgentKey: step.Key}
	}
	return rows
}

// tellPassedOver says what the first step of issue passed over, the plans of earlier owners
// (passOverEarlierOwners): one log line for each copy it deleted, with its generation, naming the
// plan the first step runs (runs, the version in force of its generation: the owner's, or the
// default steps), and one plan-not-taken notice to the issue's architect, which names each version
// once (namedOnce). Nothing passed over tells nothing.
func (e *Engine) tellPassedOver(ctx context.Context, tx pgx.Tx, issue record.Issue, earlier []record.PlanVersion, runs record.PlanVersion) error {
	if len(earlier) == 0 {
		return nil
	}
	ran, told := "default steps", "the default steps"
	if runs.Source == record.PlanSourceOwner {
		ran = describeVersion(runs, runs.Givers())
		told = ran
	}
	for _, version := range earlier {
		e.logOnCommit(ctx, "workflow: a plan of an earlier owner is not taken", "issue", issue.Key, "generation", version.Generation,
			"version", version.Version, "document", version.ArtifactID, "giver", giversOf(version), "runs", ran)
	}
	return e.notice(ctx, tx, issue.Key, record.Notice{Kind: "plan-not-taken", Role: claim.RoleArchitect, Reason: fmt.Sprintf(
		"The first step of %s took no plan of an earlier owner: %s. It runs %s. To run a plan it did not take, give it again with register_plan as your own.",
		issue.Key, namedOnce(earlier), told)})
}

// tellNotTaken names every owner's plan the first step passed over because its
// persisted group takes none. One log line names each deleted generation, and
// one plan-not-taken notice to the issue's architect, which names each version once (namedOnce)
// and the group, so the owner learns why no plan of its own is taken. Unlike the notice of an
// earlier owner's plan alone (tellPassedOver), it offers no register_plan: no plan given for this
// issue is taken. Nothing passed over tells nothing.
func (e *Engine) tellNotTaken(ctx context.Context, tx pgx.Tx, issue record.Issue, group record.Assignment, passed []record.PlanVersion) error {
	if len(passed) == 0 {
		return nil
	}
	for _, version := range passed {
		e.logOnCommit(ctx, "workflow: a plan is not taken: the issue's group takes no owner's plan", "issue", issue.Key,
			"generation", version.Generation, "version", version.Version, "document", version.ArtifactID, "giver", giversOf(version),
			"experiment", group.Experiment, "variant", group.Variant)
	}
	return e.notice(ctx, tx, issue.Key, record.Notice{Kind: "plan-not-taken", Role: claim.RoleArchitect, Reason: fmt.Sprintf(
		"The first step of %s took no plan: %s. %s", issue.Key, namedOnce(passed), intake.GroupClause(issue.Key, group))})
}

// namedOnce names the versions a first step passed over as its plan-not-taken notice names them:
// each version of a document once, in the order it was first passed over, with the givers of all
// its copies (describeVersion). A rerun carries the owner's plan to its new generation with its
// givers and the time it was given (record.Store's CarryPlan), and a give of the version in force
// by another owner adds that owner to the copy of its own generation alone (record.Store's
// AddPlanGiver), so the versions passed over hold one copy of a version for each generation it
// ran, whose givers can differ, and the notice names the version, not its copies.
func namedOnce(versions []record.PlanVersion) string {
	var named []string
	for i, version := range versions {
		if slices.ContainsFunc(versions[:i], func(earlier record.PlanVersion) bool { return sameDocumentVersion(earlier, version) }) {
			continue
		}
		// Within one PlansInForce read the copies of one version come in the order the store gave
		// them (given_at, then generation), so read backward they name the giver the store added
		// last first, as one copy's givers do. tellPassedOver passes part of one read, in its order.
		// tellNotTaken joins two, the earlier owners' and then its owner's, which need not keep that
		// order, but its issue's group takes no plan. That group is drawn in the transaction that
		// records the issue (drawExperiments). From then on versionRefusal takes only a version it
		// stores with the source default (one that changes nothing but the text of the running task
		// default, and that version given again, retakesDefault), refuses every other give
		// PLAN_NOT_TAKEN, and taskStopped refuses every stop_task. Both lists are read from
		// PlansInForce, which reads only versions of the source owner (record's inForce), so no
		// version taken after the record is in them. So an owner's plan of such an issue was given
		// before the record, at generation 0, and nothing carries it: its first step passes it over
		// before it carries anything (planFirstStep). The joined list holds at most one copy of one
		// version.
		var givers []claim.Token
		for _, copied := range slices.Backward(versions) {
			if !sameDocumentVersion(copied, version) {
				continue
			}
			for _, giver := range copied.Givers() {
				if !slices.Contains(givers, giver) {
					givers = append(givers, giver)
				}
			}
		}
		named = append(named, describeVersion(version, givers))
	}
	return strings.Join(named, "; ")
}

// sameDocumentVersion says whether a and b are copies of one version of one document.
func sameDocumentVersion(a, b record.PlanVersion) bool {
	return a.ArtifactID == b.ArtifactID && a.Version == b.Version
}

// describeVersion names an owner's version of a plan as a log line and a notice name it: its
// version, its document and who gave it, givers (namedGivers).
func describeVersion(version record.PlanVersion, givers []claim.Token) string {
	return fmt.Sprintf("version %d of document %s, given by %s", version.Version, version.ArtifactID, namedGivers(givers))
}

// giversOf names every giver of version (record.PlanVersion.Givers), the giver the store added
// last first (namedGivers). Each log line of a version names its givers so, under the key giver.
func giversOf(version record.PlanVersion) string {
	return namedGivers(version.Givers())
}

// namedGivers names givers by their claims, as a sentence lists them (listed).
func namedGivers(givers []claim.Token) string {
	names := make([]string, len(givers))
	for i, giver := range givers {
		names[i] = string(giver)
	}
	return listed(names, "and")
}

// listed joins words as a sentence lists them, with conjunction before the last: one alone, two
// joined by it, more by commas and a last conjunction ("a", "a or b", "a, b and c").
func listed(words []string, conjunction string) string {
	if len(words) < 2 {
		return strings.Join(words, "")
	}
	last := len(words) - 1
	return strings.Join(words[:last], ", ") + " " + conjunction + " " + words[last]
}

// WritePlan queues the plan node of issue's run (planNode), the plan it carries out, read from the
// walk of the task of its plan that merges (mergingScope), where the run's work starts: at the
// run's move out of admitted (startReady at the gate's opening, which queues it on the walk of the
// first task it starts, after that task's status, writePlanOn; and transition's TriggerGateOpened
// for a run with no plan rows), after the first step has settled the plan (planFirstStep), and at a
// hand-over's carry, which re-admits an orphan at a new generation in the phase it ran in elsewhere
// (admit's readmit), so that run never leaves admitted, after the carry has written its plan rows
// (record.Store.CarryPlan). A record key that is no issue key writes nothing (recordsSteps), and
// reads no walk.
func (e *Engine) WritePlan(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	if !recordsSteps(issue) {
		return nil
	}
	s, err := e.mergingScope(ctx, tx, issue)
	if err != nil {
		return err
	}
	return e.writePlanOn(ctx, tx, issue, s.walk)
}

// writePlanOn is WritePlan on w, the walk of issue's run as its caller read it.
func (e *Engine) writePlanOn(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk) error {
	if !recordsSteps(issue) {
		return nil
	}
	return e.enqueue(ctx, tx, issue.Key, planNode(issue, w))
}

// rateRetro writes the rating the retro of s's task gave the plan onto that retro's record, in
// the transaction of the completion that ended the retro: a step record row of the retro's stored
// run (record.Store.RetroStepRun: the task and attempt the retro of the run was started as), as
// that run's start kept it (record.Run.Kept), carrying every identity field the run's start and end
// carry, the agent its start named among them, so the write makes the record where neither has
// landed yet, and the rating and its reason. It carries no moment, result or commit: the start
// and end supply them. Dispatch sets each field once, so the end and the rating merge in either order. A retro
// whose run no stored start holds, one a run opened with its retro and no step start written, is
// rated at the retro's place of the task's walk (retroStep, through the stepAt every writer of a
// step's record takes) with the latest run there, if any (record.Store.LatestRun). A record key
// that is no issue key writes nothing.
func (e *Engine) rateRetro(ctx context.Context, tx pgx.Tx, s TaskScope, rating record.PlanRating) error {
	issue := s.issue
	if !recordsSteps(issue) {
		return nil
	}
	latest, found, err := e.store.RetroStepRun(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return err
	}
	drawn, err := e.variantOf(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	write := latest.Kept
	if found {
		write.StartedAt, write.EndedAt, write.Result = nil, nil, nil
		write.StartCommit = nil
		write.StepExperiment = drawn
	} else {
		step, recorded := retroStep(s.walk, issue)
		if !recorded {
			return nil
		}
		run, _, err := e.store.LatestRun(ctx, tx, issue.Key, step.place)
		if err != nil {
			return err
		}
		write = stepWrite(issue, drawn, step.place, step.role, step.typ, string(run.Claim), run.Ref.Starts())
	}
	write.PlanRating = &rating
	return e.enqueue(ctx, tx, issue.Key, write)
}

// planHold says whether s's task is held by its plan rather than by a failure: its owner stopped
// it (record.HoldTaskStopped), or, as the task of a parent whose last step is not the owner's
// acceptance, it waits in place of its retro while a hold on its acceptance holds it
// (record.HoldForChildren), each read on the task's own standing (TaskScope.heldFor). No path that
// resumes the work of a held task resumes such a hold: a later version of the plan or a person's
// todo on a root ends a task's stop (startAtFirstStep, or waitForFirstStep for a task stopped
// before its first step), and the parent's retro starts once nothing holds it (StartHeldRetro). A
// run with no plan rows holds no task, so no plan holds it.
func planHold(s TaskScope) bool {
	if !s.walk.Stored {
		return false
	}
	at, hold := s.standing()
	return record.HeldForOf(at, hold, record.HoldTaskStopped) || record.HeldForOf(at, hold, record.HoldForChildren)
}

// planHoldRefusal is the answer to a release of the hold of s's task — the architect's retry or
// escalation (retryOrEscalate), the operator's restart (restartPhase) — where its plan holds it
// (planHold), and nil for any other hold. A retry would start the role of the phase the hold is
// from and an escalation would overwrite the reason, so each is refused with what starts the work
// again: for a stopped task a later version of its plan (RetryOfStoppedTask), for a parent held
// for its children why it still waits (heldParentWait's refusal).
func (e *Engine) planHoldRefusal(ctx context.Context, tx pgx.Tx, s TaskScope) (*intake.Refusal, error) {
	issue, w := s.issue, s.walk
	if !planHold(s) {
		return nil, nil
	}
	if s.heldFor(record.HoldForChildren) {
		wait, err := e.heldParentWaitOf(ctx, tx, issue, s.placedAt())
		if err != nil {
			return nil, err
		}
		return wait.refusal(), nil
	}
	return intake.RetryOfStoppedTask(issue.Key, w.Task, w.StoppedReason), nil
}

// pastReport is the run that a completion of a phase its issue no longer stands in reports, which
// pastReportOf decides once: a run of a phase the daemon moved the issue on from, the run of the
// step that the stop of its task ended, or no run that handoff answers.
type pastReport int

const (
	// noRunReported is a completion of no run: handoff refuses it as one of a phase the issue
	// does not stand in (NotCurrentPhase).
	noRunReported pastReport = iota
	// leftPhaseReported is the first report of a run of a phase the daemon moved the issue on from
	// without it (leftItsPhase), whatever event moved it, which handoff records on the role's row
	// and writes onto the ended step (reportEndedStep), moving nothing.
	leftPhaseReported
	// stoppedStepReported is a completion of the phase the issue is held from because its task
	// was stopped there (record.HoldTaskStopped).
	stoppedStepReported
)

// pastReportOf is the run that role's completion of reported, a phase issue no longer stands in,
// reports. A held issue stands where no role works, so no role has left its phase there
// (leftItsPhase), but a hold of an owner's plan, which stands where its issue stands: a parent held
// for its children at its retro, and a stopped task at the step the stop ended, whose own role's
// report is the run the stop ended and is no left phase's, so a run of a left phase is never also
// that run.
// A left phase is reported only if its row holds this run's started task (ranUnreported), not
// merely a claim that may have been created to look at a production check. row is the role's row
// where s's task stands, as the caller read it.
func (e *Engine) pastReportOf(ctx context.Context, tx pgx.Tx, s TaskScope, row record.PhaseRow, entry record.Run, fact intake.HandoffComplete, reported phase.Phase) (pastReport, error) {
	left, err := e.leftItsPhase(ctx, tx, s, row, entry, fact.Role, fact.Claim)
	if err != nil {
		return noRunReported, err
	}
	switch {
	case left:
		return leftPhaseReported, nil
	case s.heldFor(record.HoldTaskStopped) && s.placedAt() == reported:
		if !planHold(s) {
			return noRunReported, nil
		}
		return stoppedStepReported, nil
	}
	return noRunReported, nil
}

// lateReport is the refusal of fact, role's report of reported, a phase issue no longer stands in,
// where issue's run has plan rows and a stop of its task ended the run the report is of. past is
// the run the report is of (pastReportOf). The report of the phase a stop holds the issue from is
// late only where its row still holds this run's started task (ranUnreported); its first sentence
// is the reason the task stores (LateReportOfStoppedTask). Every other report gets nil: the first report of a run an
// event ended, whatever step the task stands at now, which handoff takes as it takes one on an
// issue with no plan rows (leftPhaseReported); one of no run; one of a run whose plan rows are
// gone; one of the retro or the merge; one of a task whose issue left the workflow
// (HANDOFF_NOT_CURRENT_PHASE); and one of a step other than the one the stop ended. The refusal
// writes nothing itself: the caller answers it after the lingering tree's and keeps the report's
// handoff record (spendLateHandoff). row is the role's row where s's task stands, as the caller
// read it, and entry the run of the role's entry there (entryRunIn).
func (e *Engine) lateReport(s TaskScope, row record.PhaseRow, entry record.Run, fact intake.HandoffComplete, reported phase.Phase, past pastReport) *intake.Refusal {
	issue, w := s.issue, s.walk
	if past != stoppedStepReported || !w.Stored {
		return nil
	}
	// The report is of the role's own step, so of two steps that run as step, only the one the stop
	// ended (the task keeps its place at its stop) is late.
	at, ok := w.placeOfRole(fact.Role)
	if !ok || at != w.Place || at.Kind != record.PlaceStep || !e.ranUnreported(issue, row, entry, fact.Claim) {
		return nil
	}
	return intake.LateReportOfStoppedTask(issue.Key, w.Task, w.StoppedReason, at.Position, w.Steps[at.Position-1].Role, fact.HandoffRecord != "")
}

// spendLateHandoff keeps the handoff record fact names, a late report lateReport refused, as its
// role's last one (record.PhaseRow.LastHandoff), and writes nothing else: the issue, its task and
// the rest of the row stand as they were, and no movement is marked. The record counts as used, so
// the step's next run is refused it (HANDOFF_NOT_NEW) and writes a handoff of its own, as the
// refusal tells the agent. A report that names no record writes nothing. row is the role's phases
// row as handoff read it in this transaction, which nothing has written since.
func (e *Engine) spendLateHandoff(ctx context.Context, tx pgx.Tx, fact intake.HandoffComplete, row record.PhaseRow) error {
	if fact.HandoffRecord == "" || row.LastHandoff == fact.HandoffRecord {
		return nil
	}
	row.LastHandoff = fact.HandoffRecord
	return e.store.PutPhase(ctx, tx, row)
}

// beforeItsWork says whether issue stands before its first step: admitted, or a root waiting
// there on a person (enterAwaiting). Its task has not started, so a first plan takes it.
func beforeItsWork(issue record.Issue) bool {
	return issue.Phase == phase.Admitted || issue.Phase == phase.AwaitingPerson
}

// planRatingRefusal is the rule of which completion carries the rating of the plan, judged where
// the retro ends: handoff reads it on the issue as the completion's own transaction reads it, under
// the lock every fact applies under, which is the read its TriggerRetroCompleted ends the retro on.
// The route held what no state of the issue changes: the rating's form (api's planRatingOf) and
// whether the caller must rate (intake.HandoffComplete.MustRate). endsRetro is whether this
// completion ends the retro, and reported the phase it is of, which the refusal names. The
// completion that ends the retro with no rating from a caller that must rate is refused
// PLAN_RATING_REQUIRED, and any other completion that carries one PLAN_RATING_UNEXPECTED; nil is
// no refusal.
func planRatingRefusal(fact intake.HandoffComplete, endsRetro bool, reported phase.Phase) *intake.Refusal {
	what := fmt.Sprintf("this completion of phase %s of %s", reported, fact.Issue)
	switch {
	case endsRetro && fact.PlanRating == nil && fact.MustRate:
		return intake.PlanRatingRequired(what)
	case !endsRetro && fact.PlanRating != nil:
		return intake.PlanRatingUnexpected(what)
	}
	return nil
}
