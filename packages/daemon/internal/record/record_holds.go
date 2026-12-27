package record

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// Hold is a held issue's hold: the phase it left, why it is held when the hold has a reason, and
// when it began where the record holds that (Since). An issue whose phase is not held has none, so
// a standing written with no hold (PhaseCopy.Hold nil) ends its reason.
//
// From is "" for a hold whose origin the record does not know: a hold an earlier release left with
// no phase (issues.held_from null), which the step-run upgrade keeps unknown on its task
// (PlanTask.HoldOriginUnknown) rather than reading the admitted of its task's place into it. Such
// an issue stands at held itself (StandsAt, PlacedAt), and the copy writes its From as null
// (PutStanding), so Dispatch's API names no phase for it. A known From is never "".
//
// Since is read from issue_holds, which each of the engine's four moves into held writes
// (workflow's holdBegan, Store.MarkHoldBegan): a failed claim's hold, the stop of a task, a
// parent's hold before its retro and the move of a task that leaves the issue held for another
// task's hold. PutStanding never writes it: a hold that began before the release that keeps the time,
// and one a test writes by hand, carries none. Nor does a hold whose origin the record does not
// know: no move of this release begins one, so a time issue_holds keeps beside it is an earlier
// hold's, and the read takes none where the copy names no origin (issueColumns).
type Hold struct {
	From   phase.Phase
	Reason HoldReason
	Since  *time.Time
}

// HoldReason is why a held issue is held.
type HoldReason string

// HoldEscalated is a hold its architect sent to the controller.
const HoldEscalated HoldReason = "escalated"

// HoldTaskStopped is a hold whose issue's owner stopped the task it ran (workflow's taskStopped):
// the task keeps its place and the reason it was stopped for (PlanTask.StoppedReason, StopTask).
// A later version of the plan that changes the task, or a person's todo on a root, ends the hold:
// a task whose work ran starts again at its first step, and a task stopped before its first step
// (TaskPlace.Started) waits for that step again, as a task never stopped does.
const HoldTaskStopped HoldReason = "task-stopped"

// HoldForChildren is a hold that stands in place of the retro of an issue whose task's last step
// is not the owner's acceptance, while one of the three holds on its acceptance holds it: an
// issue beneath it whose work has still to happen (WorkBeneath), a root that rests on its approval
// still in the workflow, or an open Dispatch child of it (workflow's acceptanceHeld,
// dispatch://INFRA-3320 R8). From is the phase the pass of the last step moved into, the place its
// task stands at (PlacedAt), and the issue stands at its retro on every line (StandsAt), which
// holds no slot: the retro starts once none of them holds it.
const HoldForChildren HoldReason = "children"

// HoldPlanSinks is the hold of an issue whose change has not merged (ChangeMerged) and whose plan
// of its generation is two or more tasks with every stored needs array empty (NeedsUnrecorded),
// with no one task that merges (SinksHold, MergingTaskOf: not one standing at its merge with every
// other done). No writer of this release stores such a plan, since intake holds a plan of two or
// more tasks to one task that no task needs (plan.Supported), so this release holds it. Every task
// of such a plan is needed by no task, and this release takes an issue's merge only from the one
// such task, so its work would end done with no merge, or each task passed with no merge to wait
// for. At merging, such a plan has two tasks at their merges, or one there while another has work:
// the hold starts no merger, and a pull request of one of them that merges anyway moves that task
// alone on (workflow's takeHeldTaskMerge). It holds its issue at the daemon's
// boot, at the load of its state and at a carry of it (Store.CarryPlan), and the workflow core steps
// none of its work. Its architect is told the plan's version and the version that ends the hold
// (PlanSinksWords). Any later version intake takes records the needs of a plan of two or more tasks,
// or holds one task, so it ends the hold: the issue's standing derives from its tasks again. A plan
// whose needs are recorded is not held, whatever number of its tasks no task needs: intake holds
// such a version to one (plan.Supported), and the work that makes several legal keeps this hold. The
// wire value names the release that first took it: plan-sinks.
const HoldPlanSinks HoldReason = "plan-sinks"

// ChangeUnmerged says whether an issue that stands at at with hold has not merged its change: it
// stands, and is held from, neither verifying nor done. An issue in verifying or at done has merged
// its change, and is not held for its plan's unrecorded needs (SinksHold): a version
// registered there is kept as a request for the next change rather than written, so a hold there
// could not end (LEGION's decision of 2026-12-20).
func ChangeUnmerged(at phase.Phase, hold *Hold) bool {
	from := at
	if at == phase.Held && hold != nil {
		from = hold.From
	}
	return from != phase.Verifying && from != phase.Done
}

// ChangeMerged says whether issue, as its record holds it, has merged its change or left the
// workflow: its copy stands, or is held from, verifying or done (ChangeUnmerged), or its own state
// is verifying or done (IssueVerifying, the merge of its task that merges taken, or IssueDone, the
// issue closed, left or parked at done). It reads the issue's record and never where its tasks put
// it: tasks that each stand done or passed, with no task's merge taken as the issue's, derive done,
// and that is the stand the hold of its plan's unrecorded needs keeps it out of (SinksHold).
func ChangeMerged(issue Issue) bool {
	if !ChangeUnmerged(issue.Phase, issue.Hold) {
		return true
	}
	return issue.OwnState == IssueVerifying || issue.OwnState == IssueDone
}

// NeedsUnrecorded says whether tasks, the tasks of one version of a plan, each with its needs
// (needs), are the shape the hold of a plan's unrecorded needs holds (HoldPlanSinks): two or more
// tasks, and no needs among them. A plan of one task records no needs and needs none, and no
// writer of this release stores a plan of two or more tasks without needs, since intake holds it to
// one task that no task needs (plan.Supported). It reads no plan source, and it holds rows of this
// shape whatever their source: an omitted needs value and an empty one are stored alike
// (plan_tasks.needs is text[] not null default '{}').
func NeedsUnrecorded[T any](tasks []T, needs func(T) []string) bool {
	if len(tasks) < 2 {
		return false
	}
	for _, task := range tasks {
		if len(needs(task)) > 0 {
			return false
		}
	}
	return true
}

// NeedsUnrecorded says whether p's tasks are the shape the hold of a plan's unrecorded needs holds
// (NeedsUnrecorded): two or more task rows, and every needs array empty. A run with no plan rows
// holds none.
func (p *StoredPlan) NeedsUnrecorded() bool {
	return p != nil && NeedsUnrecorded(p.Tasks, func(task PlanTask) []string { return task.Needs })
}

// SinksHold says whether issue, whose plan in force at its generation is stored, is held for that
// plan's unrecorded needs (HoldPlanSinks), and answers the plan's tasks, each needed by no task: a
// plan of two or more tasks with every stored needs array empty (StoredPlan.NeedsUnrecorded) with
// no one task that merges (StoredPlan.MergingTask), of an issue whose change has not merged
// (ChangeMerged), at merging included (LEGION's ruling of 2026-12-20). A plan whose needs are
// recorded is never held, whatever number of its tasks no task needs. Such a plan of which one task
// stands at its merge and every other is done gives that one the issue's merge (MergingTaskOf), so
// its issue is not held and a merged pull request of it moves the issue on; an issue in verifying
// or at done is left as it stands.
func SinksHold(issue Issue, stored *StoredPlan) ([]string, bool) {
	if stored == nil || ChangeMerged(issue) || !stored.NeedsUnrecorded() {
		return nil, false
	}
	if _, merges := stored.MergingTask(); merges {
		return nil, false
	}
	return stored.Sinks(), true
}

// PlanSinksWords is what the hold of issue for the unrecorded needs of stored, its plan, says
// (HoldPlanSinks): the version of the plan, its tasks (sinks: with no needs recorded, each is
// needed by no task), and the version that ends the hold, which its architect registers. It names
// a version the plan's rules take: one that keeps every task of stored with its steps and no
// needs, which a later version may not change for a task that started (plan.RunningChange) or
// finished (intake.FinishedTask), and adds one task that needs every one of sinks, so that task
// alone is needed by no task. The needs are the rows' own, never the plan document's, whatever its
// blocks say. The held notice to the architect carries it with what the hold does to the agents'
// reports (PlanSinksNoticeWords), and the refusal of a completion with what its worker does
// (PlanSinksHeldInstruction).
func PlanSinksWords(issue string, stored *StoredPlan, sinks []string) string {
	return fmt.Sprintf("Version %d of the plan of %s at generation %d holds %d tasks (%s) and records no needs for any of them. "+
		"This release takes an issue's merge "+
		"only from the one task of its plan that no task needs, so it cannot tell which task of this plan merges. Legion holds %s "+
		"and steps none of its work until its architect registers a new version of the plan (register_plan) that keeps every task "+
		"of version %d with its steps and no needs, even where the plan's document names needs for them, and adds one new task "+
		"that needs %s, so that new task alone is needed by no task. A later version can change only the text of a task that has "+
		"started, and nothing of a task that is done, so a version that gives one of them needs is refused. That version ends "+
		"the hold.",
		stored.Version.Version, issue, stored.Version.Generation, len(stored.Tasks), strings.Join(sinks, ", "), issue,
		stored.Version.Version, strings.Join(sinks, " and "))
}

// PlanSinksNoticeWords is the held notice's summary for the hold words says (PlanSinksWords): the
// architect is told that its agents' reports are refused until the version arrives, and that they
// wait for it.
func PlanSinksNoticeWords(words string) string {
	return words + " Until that version is registered, every completion this issue's agents send is refused " + PlanSinksHeldCode +
		", nothing of it is recorded, and each agent keeps its work and waits for the version."
}

// PlanSinksHeldCode is the code of the refusal of a completion of an issue held for its plan's
// unrecorded needs (HoldPlanSinks): 409, unspent, its words the hold's (PlanSinksWords) and then
// what its worker does (PlanSinksHeldInstruction). The wire value names the release that first
// took it: PLAN_SINKS_HELD.
const PlanSinksHeldCode = "PLAN_SINKS_HELD"

// PlanSinksHeldInstruction is what a PLAN_SINKS_HELD refusal of a completion tells the worker after
// the hold's words: the one text the plugins' PLAN_SINKS_HELD_INSTRUCTION holds. It is the
// completion's alone; another call refused for the hold is told PlanSinksWorkerCallInstruction or
// PlanSinksArchitectCallInstruction.
const PlanSinksHeldInstruction = "do not give up and keep your work: end this turn without completing, and send this same " +
	"completion again once the architect has registered the new version of the plan"

// PlanSinksWorkerCallInstruction is what a PLAN_SINKS_HELD refusal of a worker's call other than a
// completion (a move back, a retro report, a declared wait) tells it after the hold's words: the
// call changed nothing, sending it again changes nothing while the hold stands, and the issue is
// held until the version its architect registers ends the hold.
const PlanSinksWorkerCallInstruction = "This call changed nothing, and sending it again changes nothing while the hold " +
	"stands: keep your work, end this turn, and wait for the architect to register the version of the plan that ends the hold."

// PlanSinksArchitectCallInstruction is what a PLAN_SINKS_HELD refusal of an architect's call tells
// it after the hold's words (a sign-off, a stop of a task, a report or withdrawal of a defect, a
// close of a root, a move back from the acceptance): the call changed nothing, sending it again
// changes nothing while the hold stands, and the one thing that ends the hold is the version its
// architect registers.
const PlanSinksArchitectCallInstruction = "This call changed nothing, and sending it again changes nothing while the hold " +
	"stands: the issue's architect registers the version of the plan that ends the hold first (register_plan)."

// TaskStanding is where an issue stands for one task alone, whose place's phase is at (PhaseAt)
// and whose state is state: at itself, and for a held task held from at for its hold's reason
// (reason, PlanTask.HoldReason), or for a stopped task held from at for its stop
// (HoldTaskStopped). originUnknown is PlanTask.HoldOriginUnknown: a held or stopped task whose
// hold came from no phase the record knows is held from no phase (Hold.From ""), for the same
// reason, never from the admitted its place at no act derives. It is the one reading of a task's
// own standing: where one task stands starts from it (StandingOfTask), which keeps the issue's own
// states in the cases it lists; and the derivation of an issue's phase from its tasks ranks it
// (workflow's issuePhaseOfTasks).
func TaskStanding(at phase.Phase, state TaskState, reason HoldReason, originUnknown bool) (phase.Phase, *Hold) {
	from := at
	if originUnknown {
		from = ""
	}
	switch state {
	case TaskHeld:
		return phase.Held, &Hold{From: from, Reason: reason}
	case TaskStopped:
		return phase.Held, &Hold{From: from, Reason: HoldTaskStopped}
	}
	return at, nil
}

// StandingOfTask is where task, a task of an issue's plan, stands, task's place on line, the line
// of phases it walks (Line), deriving its phase (PhaseAt): the task's own phase and hold
// (TaskStanding), with the issue's own states that no task row holds kept over it. It reads task's
// state (PlanTask.State), place (PlanTask.Place), hold reason (PlanTask.HoldReason) and whether its
// hold's origin is unknown (PlanTask.HoldOriginUnknown), whether line holds the merge
// (phase.Merging), and of issue its own states alone: its wait on its children (ChildrenWait), its
// wait on a person (Awaiting) and the state of its own it was moved into (OwnState). It never reads
// the phase or the hold the record keeps as Dispatch's copy (Issue.Phase, Issue.Hold), so a copy
// left stale moves no reader of a task.
//   - The task whose start the issue's wait on its open Dispatch children holds (Issue.WaitHolds:
//     the wait's owner, ChildrenWait.Owner, running at the phase of that start) stands in
//     awaiting_children, its task at the place of that start (workflow's awaitChildren). Every other
//     task stands where its own row puts it, a task at the same phase among them.
//   - A task at no act (admitted) of a root that waits on a person before its first step stands in
//     awaiting_person, and one of an issue parked at done (OwnState done) stands in done.
//   - A done task whose line holds the merge stands in verifying, with no hold, while its issue's
//     close waits (OwnState verifying). Line adds the retro and the merge only to the line of the
//     task that merges (plan.Line), so this case reads that task alone. Verifying is the wait of
//     that task's merge for its close (workflow's enterVerifying and derivedStanding). Its readers
//     read that task's standing: the merger's completion owed in verifying (the workflow core's
//     leftItsPhase, api's handoffPosition) and a pull request opened from its branch after the
//     merge (workflow's pullRequestOpened).
//
// A held or stopped task stands in its own hold (TaskStanding). A left task stands in done. A done
// task stands in done too, except the done task whose line holds the merge while its issue's close
// waits. It is the one rule of where a task stands: the workflow's scope of one task
// (workflow's TaskScope.standing), the held tasks of a plan (HeldTasks) and the completion route's
// position of the completing task (api's handoffPosition) each read it.
func StandingOfTask(issue Issue, task PlanTask, line []phase.Phase) (phase.Phase, *Hold) {
	at, hold := TaskStanding(PhaseAt(line, task.Place, task.State), task.State, task.HoldReason, task.HoldOriginUnknown)
	switch {
	case issue.WaitHolds(task, at):
		return phase.AwaitingChildren, nil
	case at == phase.Admitted && issue.Awaiting != nil:
		return phase.AwaitingPerson, nil
	case at == phase.Admitted && issue.OwnState == IssueDone:
		return phase.Done, nil
	case task.State == TaskDone && issue.OwnState == IssueVerifying && slices.Contains(line, phase.Merging):
		return phase.Verifying, nil
	}
	return at, hold
}

// HeldTask is a task of an issue's plan that stands held (HeldTasks): its id, the phase its
// hold is from, the reason of that hold (HoldTaskStopped for a stopped task), the role that works
// the place it stands at (PlaceRole over the plan step there, the role a retry of it starts, which
// is never the architect's at admitted: no hold is from admitted), and whether it is stopped,
// whose hold its stop is.
type HeldTask struct {
	Task    string
	From    phase.Phase
	Reason  HoldReason
	Role    claim.Role
	Stopped bool
}

// HeldTasks is each task of stored, the plan of issue's run, in task id order, that stands held
// (StandingOfTask, on Line): a held task and a stopped task. It is the one rule of which tasks an
// owner's decision on a hold is of (the workflow's heldScope) and of which held task a retry of a
// claim is of (api's heldTaskOfClaim). None where stored is nil.
func HeldTasks(issue Issue, stored *StoredPlan) []HeldTask {
	if stored == nil {
		return nil
	}
	merging, _ := stored.MergingTask()
	var held []HeldTask
	for _, task := range stored.Tasks {
		steps := stored.Steps[task.Task]
		at, hold := StandingOfTask(issue, task, Line(steps, task.Task == merging))
		if at != phase.Held || hold == nil {
			continue
		}
		held = append(held, HeldTask{Task: task.Task, From: hold.From, Reason: hold.Reason, Role: PlaceRoleAt(steps, task.Place),
			Stopped: task.State == TaskStopped})
	}
	return held
}

// StartHeldByChildren says whether the start of task of stored, the plan of issue's run, at at is
// held by issue's wait on its open Dispatch children: the plan holds task, and the wait holds its
// start (Issue.WaitHolds), as StandingOfTask reads it. A task the plan does not hold, a task that
// is not the wait's owner or is not running, the empty phase and a run with no plan rows, whose
// wait can name no task, are never held.
func StartHeldByChildren(issue Issue, stored *StoredPlan, task string, at phase.Phase) bool {
	row, ok := stored.TaskOf(task)
	return ok && at != "" && issue.WaitHolds(row, at)
}

// Awaiting is what a root in awaiting_person waits on: an ask its architect opened on the root
// (Ask, the ask's id), or the closed design gate at a spec version (GateVersion) on the document
// it registered (Artifact); when a person answered it (AnsweredAt, nil until then), with what
// (AnsweredBy) and that act's own detail (AnsweredDetail: the ask acted on, who closed it, or the
// version and reason of the review); for an act of a document, a person's review or a newer
// version, that document (AnsweredDocument), written beside the detail by the same answer; and
// where on Dispatch the wait began (Since): the newest hand-back the architect made since it was
// last given work (Issue.DeclaredSeq). It is a snapshot of the wait's subject; what else is still
// with the person is the root's asks (RootAsk). A person's act Dispatch recorded at or before
// Since never answers the wait. An answered root stands in the line's returned part (Waiting) and
// resumes on the slot it holds.
//
// AnsweredDocument is nil for every other answer and for every answer an earlier release wrote,
// but a changes request one wrote before this release's migration (20261112215432_delivery_resume),
// which that migration gives the version it read from the detail and no document or step. An
// answer that records no document is read as of the document the wait records (Artifact) and the
// step of the row that holds it, and where that is none too, as of the step the resume speaks of;
// a review that records no version is asked as a sender that knows no version asks, at the version
// the gate holds approved (workflow.SupersedingApproval).
type Awaiting struct {
	Ask              string
	GateVersion      int
	Artifact         string
	AnsweredAt       *time.Time
	AnsweredBy       Answer
	AnsweredDetail   string
	AnsweredDocument *AnsweredDocument `json:",omitempty"`
	Since            EventMark
}

// AnsweredDocument is what the act that answered a root's wait was of, where that act is a
// person's review or a newer version of a document: the Dispatch artifact id of the document
// (Artifact), the step whose gate row held it at the answer (Step), and for a review the version
// it was of (Version: the version a changes request reviewed or an approval approved). The answer
// writes the three together (workflow's answerWait), so the resume asks whether that review is
// still the person's word (workflow.SupersedingApproval) of a number, never of the detail, which is
// display text, and of the gate of that step, and names that document, which under a deployment
// that gates more than one step need not be the step it speaks of, while a wait on a question
// records no document of its own. The step is recorded because the document need not stay on any
// row: a registration of another document on that step starts a fresh row in its place
// (workflow's answeredStep).
//
// Version is 0 for a newer version, which is no review, and for an approval the gates.design: off
// rule gave (workflow's leaveGateOff). Artifact and Step are "" for a changes request the migration
// gave its version alone, Artifact also where the wait the act answered names no document, and Step
// also where no row held the document at the answer.
type AnsweredDocument struct {
	Version  int        `json:",omitempty"`
	Artifact string     `json:",omitempty"`
	Step     DesignStep `json:",omitempty"`
}

// Answer is the act that answered a root's wait, which the task resuming its architect names.
type Answer string

const (
	// AnsweredByAsk is a person's answer, resolution or reply on the ask the root waits on.
	AnsweredByAsk Answer = "ask"
	// AnsweredByRetraction is Dispatch's settlement retracting the last ask of the root's wait still
	// with the person, whose ask block left the spec: no person can answer it any more.
	AnsweredByRetraction Answer = "retracted"
	// AnsweredByClosed is a close, by anyone who is not a person, of the last ask of the root's wait
	// still with the person: the question is gone, so nobody will answer it.
	AnsweredByClosed Answer = "closed"
	// AnsweredByReply is a person's act on another ask of the root.
	AnsweredByReply Answer = "reply"
	// AnsweredByTurn is a session handing the last question of the root's wait still with the person
	// to the agent's turn: a progress note leaves no question with the person, so the architect
	// looks again.
	AnsweredByTurn Answer = "turn"
	// AnsweredByApproval is the root's design gate standing open: a person's approval of the
	// root's spec, or a registration under gates.design: off, where nobody approved it. A wait on
	// a closed gate that gates.design: off answered (workflow's leaveGateOff) is recorded as this
	// too, since the API's answeredBy has no value of its own for it; its AnsweredDetail marks it,
	// so the resume never says a person approved the spec.
	AnsweredByApproval Answer = "approved"
	// AnsweredByChanges is a person's changes request on the root's spec, which the gate records
	// as told with its reason.
	AnsweredByChanges Answer = "changes_requested"
	// AnsweredByVersion is a spec version newer than the one waited on, which hands the approval
	// request back to the architect.
	AnsweredByVersion Answer = "version"
	// AnsweredByDecline is a person's decline to answer an ask of the root, the one the wait
	// names or any other: they closed the question with no answer, so nobody will answer it, and
	// the detail is that ask. The resume prints what Dispatch wrote for the asking agent and the
	// person's own note, kept on the ask's mirror row (RootAsk.Decline).
	AnsweredByDecline Answer = "declined"
)

// ChildrenWait is the phase start a parent held when it entered awaiting_children because a
// Dispatch child of it was still open (Issue.ChildrenWait), nil for none. Owner is the one task of
// the issue's plan whose start it holds. Start is the phase whose start was held — planning,
// implementing, testing, reviewing, step or accepting; Task the task its transition wrote and
// Reason that transition's reason, which the return names (dispatch://INFRA-3320 R12); Since when
// the wait on the children began; and Children the children that held the wait. The daemon
// resumes the parent from this when no open child is left (workflow's ReturnFromChildren): a held
<<<<<<< HEAD
// planning or implementing starts that phase, and a held testing, reviewing or accepting, or a
// held step after the implementer's, starts the first step of that task's walk after the
// implementer's where that step stands at or before it (ReturnsPastImplementing), testing on today's line, and
// the held start itself where the walk holds no such step or the pull request merged during the
// wait.
||||||| merged common ancestors
// planning or implementing starts that phase, and a held testing, reviewing or accepting, or a
// held step after the implementer's, starts the first step of that task's walk after the
// implementer's where that step stands at or before it (ReturnStep), testing on today's line, and
// the held start itself where the walk holds no such step or the pull request merged during the
// wait.
=======
// planning or implementing starts that phase, and a held testing, reviewing, step or accepting
// starts the step of that task's walk right after the last step of the type implementation at or
// before it, testing on today's line, and the held start itself where it is of that type, where no
// such step stands before it or where the pull request merged during the wait.
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
// Each task the return starts names every child of Children that merged during the wait.
type ChildrenWait struct {
	// Owner is the task whose start the wait holds, its id at the issue's generation: the column
	// issues.children_wait_owner keeps the task's name alone, and the store's read qualifies it with
	// the key and the generation of the issue row it reads (scanIssue). It is the wait's subject and
	// no copy of anything of the task: the start, the task text, the reason, the children and the
	// re-admission stay the wait's own fields below. A task of another generation, or another task
	// of the same name a later version of the plan writes after the wait is gone, is never it: each
	// move that opens a generation clears the wait with its owner (SetChildrenWait).
	Owner TaskID
	Start phase.Phase
	Task  string
	// TaskPull is the selection made when Task was composed, unknown for legacy text.
	TaskPull PullRequestSnapshot `json:"-"`
	Reason   string
	Since    time.Time
	// Children is the key of every Dispatch child that held the parent while it waited: the open
	// children the move into the wait named, and each child a later admission pass found open
	// under the waiting parent (dispatch://INFRA-3320 R12).
	Children []string
	// Readmission is the person's re-admission the held start would have named, which the start
	// the return writes names in its place (workflow's ReturnFromChildren, start), nil for none
	// (issues.children_wait_readmission): the start of a held root's held phase that a person's todo
	// released (workflow's releaseHeldRoot, retryPhase), and the start of a member a re-admitted
	// tree's first run brought back (StartPromotedWorker), each held for the open children. So the
	// return launches the claim without waiting out the hour of its failed launches, as the held
	// start would have.
	Readmission *Readmission
}

// SetChildrenWait writes wait as i's wait on its open Dispatch children (ChildrenWait), its owner
// among it, nil for none. It is the one writer of the field, and no other code assigns it: the
// store's read of the row writes the wait it reads here (scanIssue), the move into
// awaiting_children sets it (the workflow's awaitChildren), a child a later admission pass finds
// open under the waiting parent keeps it with the children added (KeepWaitChildren), and the
// return out of awaiting_children (goBack), the owner's stop by its architect (the workflow's
// taskStopped), a re-admission (admit's readmit), an adoption (the workflow's moveIntoTree), a
// leave (endTaskWithLeave) and a next change's start and end (StartNextChange, endChange) clear
// it, owner and all. A wait written where i holds none is a move into it, so it begins there:
// ChildrenWaitedAt takes the wait's moment (ChildrenWait.Since) and outlives the wait (the
// workflow core's leftItsPhase); beside this, only the store's read writes that mark, the one its row
// holds, after the wait. A wait written where i holds one, and a clear, leave ChildrenWaitedAt as
// it stands. It reads no phase of i.
func (i *Issue) SetChildrenWait(wait *ChildrenWait) {
	if held := i.ChildrenWait; wait != nil && held == nil {
		since := wait.Since
		i.ChildrenWaitedAt = &since
	}
	i.ChildrenWait = wait
}

// WaitsOnChildren says whether i holds a wait on its open Dispatch children (ChildrenWait): the
// gate of every read of the start the wait holds. It reads the wait, the issue's own record of it,
// and never the phase the record keeps as Dispatch's copy, which another task's work can put
// elsewhere while the wait's owner waits.
func (i Issue) WaitsOnChildren() bool {
	return i.ChildrenWait != nil
}

// WaitHolds says whether i's wait on its open Dispatch children holds the start of task, a task of
// i's plan at i's generation, at at, the phase task's place derives: task is the wait's owner, by
// its stored identity (ChildrenWait.Owner, PlanTask.ID), it is running, and at is the phase of the
// start the wait holds. It is the one rule of which task waits on the children: no other task, a
// task of the same phase or of the same name at another generation among them, inherits the wait.
func (i Issue) WaitHolds(task PlanTask, at phase.Phase) bool {
	wait := i.ChildrenWait
	return wait != nil && !wait.Owner.zero() && wait.Owner == task.ID && task.State == TaskRunning && wait.Start == at
}

// besidesChildrenWait is steps, the running steps of i's plan rows (RunningOf), without the step of
// the task i's wait on its open Dispatch children holds (ChildrenWait.Owner): that task waits on
// the children, and no step of it is under way while another task's work puts i at a step. It
// changes steps in place and returns it.
func (i Issue) besidesChildrenWait(steps []RunningStep) []RunningStep {
	if i.ChildrenWait == nil {
		return steps
	}
	owner := i.ChildrenWait.Owner.String()
	return slices.DeleteFunc(steps, func(step RunningStep) bool { return step.Task == owner })
}

// ReturnsPastImplementing says whether a held start of held comes back, once no open child is
// left and the pull request has not merged (workflow's ReturnFromChildren, dispatch://INFRA-3320
<<<<<<< HEAD
// R12), as the first step of the issue's walk after the implementer's rather than as itself: a
// held testing, reviewing or accepting does, since each round of them before the wait ran on a base
// without the children's merges, and a held planning or implementing comes back as that phase. A
// held step, the step of a role the deployment defines, does too where its place stands after the
// implementer's: several steps can run as step, so the workflow reads that by the place the task
// stood at through the wait (workflow's Walk.returnPlace), and a step before the implementer's
// comes back as itself.
||||||| merged common ancestors
// R12), as the first step of the issue's walk after the implementer's rather than as itself
// (ReturnStep): a held testing, reviewing or accepting does, since each round of them before the
// wait ran on a base without the children's merges, and a held planning or implementing comes
// back as that phase. A held step, the step of a role the deployment defines, does too where its
// place stands after the implementer's: several steps can run as step, so the workflow reads that
// by the place the task stood at through the wait (workflow's Walk.returnPlace), and a step before
// the implementer's comes back as itself.
=======
// R12), as the step right after the last step of the type implementation at or before its place
// rather than as itself (workflow's Walk.returnPlace): a held testing, reviewing, accepting or step
// does, since each round of them after that step ran on a base without the children's merges, and
// a held planning or implementing comes back as that phase. Several steps can run as step or as
// accepting, so the workflow reads that by the place the task stood at through the wait; a held
// step of that type, and a held start with no such step before it, come back as themselves.
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
func ReturnsPastImplementing(held phase.Phase) bool {
	return held == phase.Testing || held == phase.Reviewing || held == phase.Step || held == phase.Accepting
}

// ParkedDecision is a person's decision on a tree nobody in it could hear, which the daemon
// relayed to the controller (a parked-decision notice) or kept for a root that waits for its slot
// (RelayParkedDecision). It is kept under the issue it was decided on, never under a root, so the
// tree it is owed to is read from the record whenever a start or a catch-up names it: an issue
// that changes trees takes its decisions with it with nothing to move. It stands until the one
// start task or catch-up that claimed it (ClaimedBy, the outbox row whose payload names it:
// workflow.Engine.ParkedDecisionTask names only rows nothing counting claims or holds) has told
// an architect of its issue's tree, and is deleted then — by that catch-up's publish
// (Store.ForgetKeptDecisions) or by the confirmation of the delivery that holds it (HeldBy). A
// claiming row that reached no architect hands it over instead (workflow.Engine.HandOverKept): it goes
// back to KEPT, and a fresh catch-up names it at once while its tree has an architect to tell, so
// a release never leaves it kept with nobody to name it again. A design decision that is no
// longer the person's word is deleted unnamed, by the task that asks it or by the clear of a
// generation, before it deletes the gate that records what took its place
// (workflow.ForgetSuperseded, the one forget, which Store.ClearGeneration is handed): nothing of
// it is left to tell.
type ParkedDecision struct {
	// Issue is where in Dispatch the decision was made: the issue of the ask, comment or spec it
	// was made on. It is the row's key with Ref, and what says whose debt the row is: the
	// architect of the tree this issue stands in now owes the person the answer, whatever tree it
	// stood in when the decision was made. It is empty for no row the daemon writes, since every
	// path that keeps one knows where it was made (RelayParkedDecision).
	Issue    string
	Ref      string
	Decision DecisionKind
	Actor    string
	// At and Seq place the decision: for a spec decision, where Dispatch recorded the person's
	// review (the notice's Review: Dispatch's time of it and its event's sequence, Seq 0 when
	// Dispatch gave none), so it is judged against the gate's approval mark by Dispatch's own order
	// (workflow.SupersedingApproval); the daemon's clock at keep time only where the notice carried
	// no time of the review. For an answer, resolution or reply on an ask, the daemon's clock at
	// keep time and no sequence: those are never judged against a gate. At is also the row's
	// identity with Ref (DecisionMark).
	At  time.Time
	Seq int64
	// Artifact is the Dispatch artifact id of the document a spec decision's review is of (the
	// notice's Artifact, which its relay to the controller carries too), so the kept decision is
	// asked of that document as its relay is (workflow.SupersedingApproval): a step's gate can
	// move to another document while Ref stays the step's, and the approval of that document
	// answers no review of this one. It is "" for an answer, resolution or reply on an ask, for a
	// notice that carried none, and for a row kept before the column was added, and such a
	// decision is asked of whichever document the gate holds (workflow's keptSuperseded).
	Artifact string
	// Version is the version of that document the review is of (the notice's Version, which its
	// relay carries too), so the kept decision is asked at the version the person reviewed as its
	// relay is (workflow.SupersedingApproval): an approval of a later version is the person's word
	// in the review's place, whichever of the two Dispatch marked first. It is 0 for an answer,
	// resolution or reply on an ask, for a notice that carried none, and for a row kept before the
	// column was added, and such a decision is asked at the version its gate holds approved.
	Version int
	// ClaimedBy is the outbox row claiming it, 0 when no row does; HeldBy is the claim and the
	// delivery id of the queued start task holding it, the zero value when none does.
	ClaimedBy int64
	HeldBy    DeliveryHold
}

// Mark is the mark a task names d by (DecisionMark): the row's identity, what the task says of
// it, and Dispatch's sequence of its review, the document reviewed and its version, which a send
// asks the gate with.
func (d ParkedDecision) Mark() DecisionMark {
	return DecisionMark{Ref: d.Ref, At: d.At, Issue: d.Issue, Decision: d.Decision, Actor: d.Actor, Seq: d.Seq,
		Artifact: d.Artifact, Version: d.Version}
}

// DeliveryHold is the claim token and delivery id of a start's task queued on an architect's
// claim, which holds what that task names until that delivery is confirmed (the rows are told) or
// retired (the hold is cleared and the rows are KEPT again). The delivery keeps its id across every
// take-back and resend; a write of another delivery that names decisions over the claim's row
// takes over what the delivery held (internal/store's holdKeptDecisions). The zero value is no
// hold.
type DeliveryHold struct {
	Claim    string
	Delivery string
}

// AwaitingPerson says whether the issue is a root waiting on a person (phase awaiting_person).
func (i Issue) AwaitingPerson() bool { return i.Phase == phase.AwaitingPerson && i.Awaiting != nil }

// Answered says whether the issue is a root a person's answer released from awaiting_person, which
// waits in the line for the resume of its architect, on the row it held through the wait
// (KeepsSlot).
func (i Issue) Answered() bool { return i.AwaitingPerson() && i.Awaiting.AnsweredAt != nil }
