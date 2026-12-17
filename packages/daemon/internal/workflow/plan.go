package workflow

import (
	"context"
	"fmt"
	"slices"
	"strconv"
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

// planNode is the plan node of issue's run: the plan walks walk, one walk for each task of the plan
// in task id order (walksOf), as Dispatch records it under the run's one id (PlanID). Its source is
// the version in force's (record.PlanVersion.Source), which each walk carries: owner, with the
// document and the version of it Legion took, or default, the project's default steps, with
// neither. It holds each task of the plan, with its steps in order, each a role or `role:key`
// (plan.Step.String), and the tasks it needs, each by the id register_plan resolved
// (record.PlanTask.Needs), [] where it needs none: the one record of the needs that Dispatch
// serves, which refuses a need naming a task the node does not hold. The node is written at the
// start of work and again, whole, at each later version Legion takes. Both read every task's walk
// with its plan rows. A run with no plan rows has the default task of record.TodaysSteps.
func planNode(issue record.Issue, walks []Walk) record.PlanRecord {
	node := record.PlanRecord{ID: PlanID(issue.Key, issue.Generation), Generation: issue.Generation, Source: record.PlanSourceDefault}
	if len(walks) > 0 && walks[0].Version.Source == record.PlanSourceOwner {
		version := walks[0].Version
		node.Source, node.PlanDocument = record.PlanSourceOwner, &record.PlanDocument{ArtifactID: version.ArtifactID, Version: version.Version}
	}
	node.Tasks = make([]record.PlanRecordTask, len(walks))
	for i, w := range walks {
		needs := append([]string{}, w.Needs...)
		node.Tasks[i] = record.PlanRecordTask{ID: w.Task, Steps: plan.Words(record.NamedSteps(w.Steps)), Needs: &needs}
	}
	return node
}

// passOverEarlierOwners deletes each plan of issue that only earlier owners gave, before its first
// step chooses its plan, so the walk never takes one, and answers the versions it passed over and
// the surviving plan of the run's generation (stored, as the caller read it). The versions are
// judged through the engine's store (record.PlansOfEarlierOwners), as a give before the first
// step judges them too (versionRefusal), so the two read one tree. The rows go in this transaction.
// An issue with no plan rows, or only its owners', is read and nothing is written.
func (e *Engine) passOverEarlierOwners(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan) ([]record.PlanVersion, *record.StoredPlan, error) {
	earlier, err := record.PlansOfEarlierOwners(ctx, e.store, tx, issue)
	if err != nil {
		return nil, nil, err
	}
	for _, version := range earlier {
		if err := e.store.DeletePlan(ctx, tx, issue.Key, version.Generation); err != nil {
			return nil, nil, err
		}
		if stored != nil && version.Generation == stored.Version.Generation {
			stored = nil
		}
	}
	return earlier, stored, nil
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

// takesNoPlan says whether group, an issue's row of groupOf, sets how the issue is done: the arm
// runs the project's default steps, and the issue takes from its owner no plan but a version that
// changes nothing but the text of its running task default (versionRefusal). It is the one answer
// the three readers of the group read — the first step (planFirstStep), register_plan (planGiven)
// and stop_task (taskStopped) —
// and it holds only the word this release carries out: the loader refuses `owner-alone`
// (config's readVariants), so no draw of this release writes it.
func takesNoPlan(group record.Assignment) bool {
	return config.PlanGroup(group.Plan) == config.PlanGroupDefault
}

// takesNoStop is the group of issue key and whether its owner stops none of its tasks: a group
// that takes no plan from its owner (takesNoPlan) takes no stop of its tasks either. The refusal of
// a stop (taskStopped) and every text that offers stop_task (ciActsOf) read this one answer, so the
// offer and the refusal cannot disagree.
func (e *Engine) takesNoStop(ctx context.Context, tx pgx.Tx, key string) (record.Assignment, bool, error) {
	group, err := e.groupOf(ctx, tx, key)
	return group, takesNoPlan(group), err
}

// ciActs is what the owner of a task can do before its CI passes, which the ci-failed notice
// (ciFailedNotice), the notice of a fix whose branch cannot be named (refuseFixName), the
// retro-held notice of a hold for CI (endHoldNotice) and the CI_PENDING refusal (endHoldRefusal)
// each offer from this one value: send the task back with request_backward_move, always, and stop
// its task with stop_task (Stop) only where that stop is taken.
type ciActs struct{ Stop bool }

// ciActsOf is the ciActs of issue on w, the walk of its run: the stop where the issue runs a
// plan's task, its walk having plan rows and its group taking its owner's stop (takesNoStop). An
// issue with no plan rows has no task to stop, and a group that runs the project's default steps
// answers a stop PLAN_NOT_TAKEN.
func (e *Engine) ciActsOf(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk) (ciActs, error) {
	if !w.Stored {
		return ciActs{}, nil
	}
	_, none, err := e.takesNoStop(ctx, tx, issue.Key)
	return ciActs{Stop: !none}, err
}

// decide is the owner's acts as the ci-failed notice names them after "Decide with the person:".
func (a ciActs) decide() string {
	if a.Stop {
		return "send the task back with request_backward_move, or stop it with stop_task"
	}
	return "send it back with request_backward_move"
}

// before is the owner's acts as a hold for CI names them, the retro-held notice's and the
// CI_PENDING refusal's sentence.
func (a ciActs) before() string {
	if a.Stop {
		return "To act before then, send it back with request_backward_move, or stop its task with stop_task."
	}
	return "To act before then, send it back with request_backward_move."
}

// planFirstStep settles the plan the first step of issue's run walks, in the transaction that
// starts it (gateOpened) and before the start reads it, so each run that starts its work in this
// release has plan rows. A plan an earlier owner gave is passed over first
// (passOverEarlierOwners), so nothing below carries one. A run whose generation then holds plan
// rows, the owner's own or a hand-over's carried plan, keeps them. Except on a next change
// (ownersPlanForFirstStep), one whose generation holds none takes the newest plan its owner gave,
// of any generation, including generation 0 for a plan given before the daemon recorded the issue
// (record.OwnersNewestPlan), carried from
// its start (CarryPlan without carried): each task waits at no act, and the gate's opening starts
// each task whose needs are done at the first step of its line (startReady). Where the owner gave
// none, the run takes the project's default steps (defaultRows). Nothing is passed over in silence,
// and the plan the run takes is the one the telling names (tellPassedOver). Each task takes its
// branch in the transaction that moves it into its first step (startReady, startTaskCopy), whatever
// the plan's count of tasks.
//
// An issue whose group runs the project's default steps (groupOf, takesNoPlan) takes the default
// steps: the owner's plans are passed over too (passOverOwners), and the one notice that tells
// what it passed over names the group (tellNotTaken).
func (e *Engine) planFirstStep(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	group, err := e.groupOf(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	// The run's choice of a fix is read before any pass-over deletes its rows, so the rows that
	// replace them take it again (takeFirstPlan).
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return err
	}
	choice := stored.FixChoice()
	earlier, stored, err := e.passOverEarlierOwners(ctx, tx, issue, stored)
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
		if err := e.takeFirstPlan(ctx, tx, issue, stored, choice, nil); err != nil {
			return err
		}
		return e.tellNotTaken(ctx, tx, issue, group, append(earlier, owners...))
	}
	if stored == nil {
		if stored, err = e.ownersPlanForFirstStep(ctx, tx, issue); err != nil {
			return err
		}
	}
	return e.takeFirstPlan(ctx, tx, issue, stored, choice, earlier)
}

// ownersPlanForFirstStep reads the owner's fallback plan when issue's current generation holds
// none. A next change takes no earlier generation's plan, since that plan describes the work that
// merged, so without its own plan it takes the project's default steps.
func (e *Engine) ownersPlanForFirstStep(ctx context.Context, tx pgx.Tx, issue record.Issue) (*record.StoredPlan, error) {
	if record.OnNextChange(issue) {
		return nil, nil
	}
	return record.OwnersNewestPlan(ctx, e.store, tx, issue)
}

// takeFirstPlan writes stored at the run's generation and tells what passed over earlier
// (tellPassedOver): default steps for none, a fresh copy of another generation's plan, or the
// current generation's rows kept as they are. choice was read before any pass-over deleted those
// rows, so their replacements keep both its value and settlement bit. Only an unsettled choice
// reads Config.FixesCI (defaultFixesCI where nil). Settlement records false as well as true,
// including a stop before the first step, and reentry keeps that choice under either setting.
// Already selected current-generation rows are kept without calling either writer.
// MarkRunFixesCI enables and settles; SettleRunFixesCI settles without clearing an enabled mark.
// Each task takes its branch later at its own start (startTaskCopy).
func (e *Engine) takeFirstPlan(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, choice record.FixChoice, earlier []record.PlanVersion) error {
	if stored != nil && stored.Version.Generation == issue.Generation && choice.Settled {
		return e.tellPassedOver(ctx, tx, issue, earlier, stored.Version)
	}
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
		version, tasks, steps := e.defaultRows(issue, earlierSteps, held, claims)
		if err := e.store.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		stored = &record.StoredPlan{Version: version, Tasks: tasks}
	case stored.Version.Generation != issue.Generation:
		if err := e.store.CarryPlan(ctx, tx, issue.Key, stored.Version.Generation, issue.Generation, false); err != nil {
			return err
		}
	}
	if !choice.Settled {
		choice.Enabled = defaultFixesCI
		if e.cfg.FixesCI != nil {
			choice.Enabled = *e.cfg.FixesCI
		}
	}
	if choice.Enabled {
		if err := e.store.MarkRunFixesCI(ctx, tx, issue.Key, issue.Generation); err != nil {
			return err
		}
	} else if err := e.store.SettleRunFixesCI(ctx, tx, issue.Key, issue.Generation); err != nil {
		return err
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
// document and no giver, and one task, default, whose block names no steps and so runs the
// project's default steps (Config.DefaultSteps), waiting at no act. Its steps are named from
// earlier plan steps, held key names and claim sessions (record.NameAgents). A retained key keeps
// its name even when the earlier plan's rows went away. Another agent takes the first free
// numbered role name instead. Starts use that stored name (record.StepRunClaim).
func (e *Engine) defaultRows(issue record.Issue, earlier []record.PlanStep, held []record.KeyName, claims record.NameClaims) (record.PlanVersion, []record.PlanTask, []record.PlanStep) {
	version := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Source: record.PlanSourceDefault, GivenAt: e.now()}
	task := record.PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: defaultTask, BlockText: "The project's default steps.",
		StepsByDefault: true, State: record.TaskWaiting}
	steps := record.NameAgents(earlier, held, claims, planSteps(e.cfg.Deployment.Roles, issue.Key, issue.Generation, defaultTask, e.cfg.DefaultSteps))
	return version, []record.PlanTask{task}, steps
}

// planSteps is steps as the rows of the steps of task of issue's plan at generation: each at its
// place from 1, with its agent key, the type its role has in roles, the roles the plan's steps
// can name as plan.RolesOf answers them over the engine's deployment (Config.Deployment): Legion's,
// the deployment's and the plan's own, so a role the deployment or the plan defines is stored with
// its own type, and whether it runs together with the step before it. It is the one writer of a
// stored step's type, which the step record names and the return of a failed step, the count of a
// review round and the commit of a review step read.
func planSteps(roles map[string]plan.RoleDef, issue string, generation uint64, task string, steps []plan.Step) []record.PlanStep {
	rows := make([]record.PlanStep, len(steps))
	for i, step := range steps {
		rows[i] = record.PlanStep{Issue: issue, Generation: generation, Task: task, Position: i + 1, Role: step.Role,
			Type: roles[step.Role].Type, AgentKey: step.Key, Together: step.Together}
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

// tellNotTaken says what the first step of issue, whose group runs the project's default steps
// (group), passed over: every plan of an earlier owner (passOverEarlierOwners) and of its owner
// (passOverOwners), in that order. One log line for each copy it deleted, with its generation, and
// one plan-not-taken notice to the issue's architect, which names each version once (namedOnce)
// and the group, so the owner learns why no plan of its own is taken. Unlike the notice of an
// earlier owner's plan alone (tellPassedOver), it offers no register_plan: no plan given for this
// issue is taken. Nothing passed over tells nothing.
func (e *Engine) tellNotTaken(ctx context.Context, tx pgx.Tx, issue record.Issue, group record.Assignment, passed []record.PlanVersion) error {
	if len(passed) == 0 {
		return nil
	}
	for _, version := range passed {
		e.logOnCommit(ctx, "workflow: a plan is not taken: the issue's group runs the project's default steps", "issue", issue.Key,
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
// walk of each task of its plan (readWalks), where the run's work starts: at the run's move out of
// admitted (startReady at the gate's opening, which queues it on the walks of the plan as the
// first task it starts left them, after that task's status, writePlanOn; and transition's
// TriggerGateOpened for a run with no plan rows), after the first step has settled the plan
// (planFirstStep), and at a hand-over's carry, which re-admits an orphan at a new generation in
// the phase it ran in elsewhere (admit's readmit), so that run never leaves admitted, after the
// carry has written its plan rows (record.Store.CarryPlan). A record key that is no issue key
// writes nothing (recordsSteps), and reads no walk.
func (e *Engine) WritePlan(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	if !recordsSteps(issue) {
		return nil
	}
	walks, err := readWalks(ctx, e.store, tx, issue)
	if err != nil {
		return err
	}
	return e.writePlanOn(ctx, tx, issue, walks)
}

// writePlanOn is WritePlan on walks, the walk of each task of issue's run as its caller read them.
func (e *Engine) writePlanOn(ctx context.Context, tx pgx.Tx, issue record.Issue, walks []Walk) error {
	if !recordsSteps(issue) {
		return nil
	}
	return e.enqueue(ctx, tx, issue.Key, planNode(issue, walks))
}

// rateRetro writes the rating the retro of s's task gave the plan onto that retro's record, in
// the transaction of the completion that ended the retro: a step record row whose id is the id of
// the retro's latest run (StepID, from the count of starts that began it, record.Store.LatestRun),
// at the retro's place of the task's walk (stepAt: its task's retro for a run with plan rows,
// the task default's for one with none), carrying every identity field the run's start and end
// carry, the agent its start named among them, so the write makes the record where neither has
// landed yet, and the rating and its reason. It carries no moment and no result, which are the
// end's. Dispatch sets each field once, so the end and the rating merge in either order. The
// retro's step comes from retroStep, through the stepAt every writer of a step's record takes, so
// a record key that is no issue key writes nothing.
func (e *Engine) rateRetro(ctx context.Context, tx pgx.Tx, s TaskScope, rating record.PlanRating) error {
	issue, w := s.issue, s.walk
	step, recorded := retroStep(w, issue)
	if !recorded {
		return nil
	}
	latest, _, err := e.store.LatestRun(ctx, tx, issue.Key, step.place)
	if err != nil {
		return err
	}
	drawn, err := e.variantOf(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	write := stepWrite(issue, drawn, step.place, step.role, step.typ, string(latest.Claim), latest.Ref.Starts())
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

// fixOrCIHoldOf says whether a task standing at with hold, its own standing (TaskScope.standing,
// which no copy of the issue carries), is held for a fix of the task or for the CI of its head,
// whatever its walk: holds no plan makes, so planHold never reads them. Two moves end either:
// moveFromHold, and, for a hold at the task's end (atTaskEndOf), StartHeldRetro's release into the
// retro.
func fixOrCIHoldOf(at phase.Phase, hold *record.Hold) bool {
	return record.HeldForOf(at, hold, record.HoldForFix) || record.HeldForOf(at, hold, record.HoldForCI)
}

// planHoldRefusal is the answer to a release of the hold of s's task — the architect's retry or
// escalation (retryOrEscalate), the operator's restart (restartPhase) — where its plan holds it
// (planHold), or its fix or its CI does (fixOrCIHoldOf), and nil for any other hold. A retry would
// start the role of the phase the hold is from and an escalation would overwrite the reason, so
// each is refused with what starts the work again: for a stopped task a later version of its plan
// (RetryOfStoppedTask), for a parent held for its children why it still waits (heldParentWait's
// refusal), and for a task held for its fix or its CI what it waits for (endHoldRefusal).
func (e *Engine) planHoldRefusal(ctx context.Context, tx pgx.Tx, s TaskScope) (*intake.Refusal, error) {
	issue, w := s.issue, s.walk
	fixOrCI := fixOrCIHoldOf(s.standing())
	if !planHold(s) && !fixOrCI {
		return nil, nil
	}
	if fixOrCI {
		return e.endHoldRefusal(ctx, tx, s)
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

// endHoldRefusal is the refusal of a release of the hold of s's task for its fix or for its CI
// (fixOrCIHoldOf, on the task's own standing), which names what ends the hold: FIX_RUNNING, the
// fix's end, which moves the task on (fixRunningReason); CI_PENDING, the CI at its task's head
// (ciWaits), each check of which starts the retro by passing, and what a failure does
// (ciFailureClause), and the owner's acts before then (ciActsOf, ciPendingReason).
func (e *Engine) endHoldRefusal(ctx context.Context, tx pgx.Tx, s TaskScope) (*intake.Refusal, error) {
	issue, w := s.issue, s.walk
	if s.heldFor(record.HoldForFix) {
		fix, err := e.store.LatestFix(ctx, tx, issue.Key, issue.Generation, w.Task)
		if err != nil {
			return nil, err
		}
		check, head := "", ""
		if fix != nil {
			check, head = fix.Check, fix.Head
		}
		return refused("FIX_RUNNING", fixRunningReason(issue.Key, w.Task, check, head)).Refusal, nil
	}
	head, waits, err := e.ciWaits(ctx, tx, issue.Key, s.taskID)
	if err != nil {
		return nil, err
	}
	acts, err := e.ciActsOf(ctx, tx, issue, w)
	if err != nil {
		return nil, err
	}
	return refused("CI_PENDING", ciPendingReason(issue.Key, head, waits, ciFailureClause(w), acts)).Refusal, nil
}

// fixRunningReason is the reason of the FIX_RUNNING refusal of a release of key's hold for the fix
// of task, for check failed at head. The check is Dispatch's text, read into the architect's
// prompt, so it is quoted, as tellChecks quotes a check's name (strconv.Quote).
func fixRunningReason(key, task, check, head string) string {
	return fmt.Sprintf("%s is held while a fix of task %s runs (check %s at %s); it goes on when the fix ends. This retry changed nothing.",
		key, task, strconv.Quote(check), head)
}

// ciPendingReason is the reason of the CI_PENDING refusal of a release of key's hold for its CI at
// head, where waits is what of that CI has not passed (ciWaits), each quoted (quotedList) as
// fixRunningReason quotes the fix's check, failure what a failure there does (ciFailureClause),
// and acts the owner's acts before then.
func ciPendingReason(key, head string, waits []string, failure string, acts ciActs) string {
	return fmt.Sprintf("%s passed its last step and waits for CI at %s: %s. Legion starts its retro when each passes; %s. %s This retry changed nothing.",
		key, head, quotedList(waits), failure, acts.before())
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
