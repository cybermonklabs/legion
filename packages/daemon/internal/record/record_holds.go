package record

import (
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// Hold is a held issue's hold: the phase it left, why it is held when the hold has a reason, and
// when it began where the record holds that (Since). An issue whose phase is not held has none, so
// ending a hold (Issue.Hold = nil) ends its reason.
//
// Since is read from issue_holds, which each of the engine's four moves into held writes
// (workflow's holdBegan, Store.MarkHoldBegan): a failed claim's hold, the stop of a task, a
// parent's hold before its retro and the move of a task that leaves the issue held for another
// task's hold. PutIssue never writes it: a hold that began before the release that keeps the time,
// and one a test writes by hand, carries none.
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

// TaskStanding is where an issue stands for one task alone, whose place's phase is at (PhaseAt)
// and whose state is state: at itself, and for a held task held from at for its hold's reason
// (reason, PlanTask.HoldReason), or for a stopped task held from at for its stop
// (HoldTaskStopped). It is the one reading of a task's own standing: the copy of an issue read for
// one task (Issue.ViewTask) starts from it, and stands where StandingOfTask puts it, which keeps
// the issue's own standing in the cases StandingOfTask lists; and the derivation of an issue's
// phase from its tasks ranks it (workflow's issuePhaseOfTasks).
func TaskStanding(at phase.Phase, state TaskState, reason HoldReason) (phase.Phase, *Hold) {
	switch state {
	case TaskHeld:
		return phase.Held, &Hold{From: at, Reason: reason}
	case TaskStopped:
		return phase.Held, &Hold{From: at, Reason: HoldTaskStopped}
	}
	return at, nil
}

// StandingOfTask is where the copy of issue read for task alone, a task of stored, the plan of
// issue's run, stands, task's place on line, the line of phases it walks (Line), deriving its
// phase (PhaseAt): the task's own phase and hold (TaskStanding), with four readings of the issue's
// own standing kept over it. It reads task's state (PlanTask.State), place (PlanTask.Place), hold
// reason (PlanTask.HoldReason) and held start (PlanTask.HeldStart), whether line holds the merge
// (phase.Merging), and of the other tasks of stored their state alone.
//   - A running task whose issue stands at that task's phase (issueStandsAt) stands where the
//     issue does: held, with the issue's hold, where the release before wrote a hold on the issue
//     alone beside its running task, which RunningOf reads as that step held; and in
//     awaiting_children where the issue waits there holding the start of that phase of that task
//     (heldStartOf), its task at the place of that start (workflow's awaitChildren). Where the
//     tasks hold starts of their own, a running task that holds none stands at its own place while
//     its issue waits on another task's start.
//   - A root that waits on a person before its first step stands in awaiting_person over the
//     admitted of a task at no act.
//   - A task waiting at no act while no other task of the plan has started stands where the issue
//     stands: plan rows written while the issue already stood in a step, before any move named a
//     place (the workflow reads such a task's place off that phase, Walk.PlaceOf). A task that
//     waits while another task has run, done among them, stands at admitted, so no step of it
//     stands before its start: no run of it is opened (workflow's OpenUncountedRuns) or ended
//     before its first step.
//   - A done task whose line holds the merge stands in verifying, with no hold, while its issue
//     stands in verifying. Line adds the retro and the merge only to the line of the task that
//     merges (plan.Line), so this case reads that task alone. Verifying is the wait of that task's
//     merge for its close (workflow's enterVerifying and derivedStanding). Its readers read the
//     copy of that task: the merger's completion owed in verifying (workflow's leftItsPhase, api's
//     handoffPosition) and a pull request opened from its branch after the merge (workflow's
//     pullRequestOpened).
//
// A held or stopped task stands in its own hold (TaskStanding), whatever the issue's. A left task
// stands in done. A done task stands in done too, except the done task whose line holds the merge
// while its issue stands in verifying. It is the one rule of where a task stands: the workflow's
// copy of an issue read for one task (workflow's scopeStanding) and the completion route's
// position of a task of a plan of several (api's handoffPosition) each read it.
func StandingOfTask(issue Issue, stored *StoredPlan, task PlanTask, line []phase.Phase) (phase.Phase, *Hold) {
	at, hold := TaskStanding(PhaseAt(line, task.Place, task.State), task.State, task.HoldReason)
	switch {
	case task.State == TaskRunning && issueStandsAt(issue, task, stored) == at:
		return issue.Phase, issue.Hold
	case at == phase.Admitted && issue.Phase == phase.AwaitingPerson:
		return issue.Phase, issue.Hold
	case task.State == TaskWaiting && task.Place.Kind == "" && !otherTaskStarted(stored, task.Task):
		return issue.Phase, issue.Hold
	case task.State == TaskDone && issue.Phase == phase.Verifying && slices.Contains(line, phase.Merging):
		return issue.Phase, nil
	}
	return at, hold
}

// HeldTask is a task of an issue's plan whose copy stands held (HeldTasks): its id, the phase its
// hold is from, the role of its step there (roleAt over the step at its place, the role a retry
// of it starts, which is never the architect's at admitted: no hold is from admitted), and
// whether it is stopped, whose hold its stop is.
type HeldTask struct {
	Task    string
	From    phase.Phase
	Role    claim.Role
	Stopped bool
}

// HeldTasks is each task of stored, the plan of issue's run, in task id order, whose copy stands
// held (StandingOfTask, on Line): a held task, a running task whose issue the release
// before held from its phase, and a stopped task. It is the one rule of which tasks an owner's
// decision on a hold is of (the workflow's heldScope) and of which held task a retry of a claim is
// of (api's heldTaskOfClaim). None where stored is nil.
func HeldTasks(issue Issue, stored *StoredPlan) []HeldTask {
	if stored == nil {
		return nil
	}
	merging, _ := stored.MergingTask()
	var held []HeldTask
	for _, task := range stored.Tasks {
		steps := stored.Steps[task.Task]
		at, hold := StandingOfTask(issue, stored, task, Line(steps, task.Task == merging))
		if at != phase.Held || hold == nil {
			continue
		}
		var stepRole claim.Role
		if task.Place.Kind == PlaceStep && task.Place.Position >= 1 && task.Place.Position <= len(steps) {
			stepRole = claim.Role(steps[task.Place.Position-1].Role)
		}
		held = append(held, HeldTask{Task: task.Task, From: hold.From, Role: roleAt(hold.From, stepRole), Stopped: task.State == TaskStopped})
	}
	return held
}

// issueStandsAt is the phase of the step issue stands at for task, of stored: where it is held,
// the phase the hold is from (StandsAt), and where it waits in awaiting_children, the phase of the
// start the wait holds of that task (heldStartOf), where the task stands (workflow's
// awaitChildren), "" for a task whose start it holds none of.
func issueStandsAt(issue Issue, task PlanTask, stored *StoredPlan) phase.Phase {
	if issue.Phase == phase.AwaitingChildren && issue.ChildrenWait != nil {
		return heldStartOf(issue, task, stored)
	}
	return StandsAt(issue)
}

// heldStartOf is the phase of the start that issue's wait on its children holds of task, of
// stored, the plan of issue's run: the task's own start (PlanTask.HeldStart), "" for a task that
// holds none, where the plan's tasks hold starts of their own (StoredPlan.HoldsStarts), which a
// parent of several tasks writes (workflow's waitsByTask); and the issue's start
// (ChildrenWait.Start) where none does, which is the wait of a plan of one task and a wait the
// release before wrote, read as before tasks held starts of their own. issue waits in
// awaiting_children.
func heldStartOf(issue Issue, task PlanTask, stored *StoredPlan) phase.Phase {
	if stored.HoldsStarts() {
		return task.HeldStart.Start
	}
	return issue.ChildrenWait.Start
}

// StartHeldByChildren says whether the start of task of stored, the plan of issue's run, at at is
// held by issue's wait on its open Dispatch children: issue waits in awaiting_children holding a
// wait (the gate issueStandsAt uses), and the phase of the start that wait holds of task
// (heldStartOf) is at. Where stored is non-nil, only a running task of stored holds a start, as
// StandingOfTask reads it; a task the plan does not hold, a task that is not running and the empty
// phase are never held. Where stored is nil, a run with no plan rows, ChildrenWait.Start is held.
func StartHeldByChildren(issue Issue, stored *StoredPlan, task string, at phase.Phase) bool {
	if issue.Phase != phase.AwaitingChildren || issue.ChildrenWait == nil || at == "" {
		return false
	}
	var row PlanTask
	if stored != nil {
		var ok bool
		row, ok = stored.TaskOf(task)
		if !ok || row.State != TaskRunning {
			return false
		}
	}
	return heldStartOf(issue, row, stored) == at
}

// otherTaskStarted says whether a task of stored other than task has left its wait: running,
// held, stopped, done or left.
func otherTaskStarted(stored *StoredPlan, task string) bool {
	return slices.ContainsFunc(stored.Tasks, func(row PlanTask) bool {
		return row.Task != task && row.State != TaskWaiting
	})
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
// Dispatch child of it was still open (Issue.ChildrenWait), nil in every other phase: the two
// change together, as Hold and held do. Start is the phase whose start was held — planning,
// implementing, testing, reviewing or accepting; Task the task its transition wrote and Reason
// that transition's reason, which the return names (dispatch://INFRA-3320 R12); Since when the
// wait on the children began; and Children the children that held the wait. The daemon resumes
// the parent from this when no open child is left (workflow's ReturnFromChildren): a held
// planning or implementing starts that phase, and a held testing, reviewing or accepting starts
// the first step of the issue's walk after the implementer's where that step stands at or before
// it (ReturnStep), testing on today's line, and the held start itself where the walk holds no such
// step or the pull request merged during the wait.
// Each task the return starts names every child of Children that merged during the wait.
type ChildrenWait struct {
	Start  phase.Phase
	Task   string
	Reason string
	Since  time.Time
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

// HeldStart is the start of one task that the open Dispatch children of its issue hold, where the
// issue's plan holds several tasks (PlanTask.HeldStart, plan_tasks.children_wait_start,
// children_wait_task, children_wait_reason and children_wait_readmission): Start, Task, Reason and
// Readmission as ChildrenWait names them, of that one task. The task stands running at the place of
// Start through the wait. The issue keeps its one ChildrenWait beside them, which the move into
// awaiting_children writes from them in the same transaction (workflow's awaitChildren), and the
// return out of awaiting_children sends each task's own start to that task's agent and clears it
// (workflow's ReturnFromChildren). A plan of one task and a run with no plan rows keep their start
// on the issue alone. The zero HeldStart holds none.
type HeldStart struct {
	Start       phase.Phase
	Task        string
	Reason      string
	Readmission *Readmission
}

// Wait is the wait of the task whose start h is, for a return that sends it (workflow's
// ReturnFromChildren): h's start, task, reason and re-admission, with the moment the issue's wait
// began and the children it was on, which issue, the issue's own wait, keeps for every task of it.
func (h HeldStart) Wait(issue ChildrenWait) ChildrenWait {
	return ChildrenWait{Start: h.Start, Task: h.Task, Reason: h.Reason, Since: issue.Since, Children: issue.Children, Readmission: h.Readmission}
}

// ReturnsPastImplementing says whether a held start of held comes back, once no open child is
// left and the pull request has not merged (workflow's ReturnFromChildren, dispatch://INFRA-3320
// R12), as the first step of the issue's walk after the implementer's rather than as itself
// (ReturnStep): a held testing, reviewing or accepting does, since each round of them before the
// wait ran on a base without the children's merges, and a held planning or implementing comes
// back as that phase.
func ReturnsPastImplementing(held phase.Phase) bool {
	return held == phase.Testing || held == phase.Reviewing || held == phase.Accepting
}

// ReturnStep is the phase a held start of held comes back as once no open child is left and the
// pull request has not merged, steps being the phases of the steps of the issue's walk in their
// order: for a held testing, reviewing or accepting (ReturnsPastImplementing), the first step
// after the implementer's in the walk's own order, where that step stands at or before held —
// testing on today's line, reviewing on a walk of an implementer, a reviewer and the owner's
// acceptance, and reviewing for a held testing on a walk that puts the reviewer before the tester;
// and held itself where no step does: where steps hold no implementer's step or no step of held,
// or hold held before the implementer's. Any other held start comes back as itself.
func ReturnStep(steps []phase.Phase, held phase.Phase) phase.Phase {
	if !ReturnsPastImplementing(held) {
		return held
	}
	implementing, at := slices.Index(steps, phase.Implementing), slices.Index(steps, held)
	if implementing < 0 || at <= implementing {
		return held
	}
	return steps[implementing+1]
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
// claim, which holds what that task names until that delivery is confirmed (the rows are told),
// retired (the hold is cleared and the rows are KEPT again) or taken back under a new id (the
// hold moves to it). The zero value is no hold.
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
