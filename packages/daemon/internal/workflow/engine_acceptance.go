package workflow

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// endChildrenFirst is what close_root's refusals over children, while an issue
// beneath is still in the workflow (one that waits in verifying refuses close_root's alone) or a
// Dispatch child is open (acceptanceHolds), tell the architect to do: wait for its status write to
// be taken, end a child by that write (record.EndChildRule), and ask the person about a child that
// no move fits. hold is what the architect holds until the person answers.
func endChildrenFirst(hold string) string {
	return endChildWords + " When a child can neither finish nor take one of these moves, ask the person. Hold the " + hold + " until they answer."
}

// endChildWords is the sentence on a status the daemon has not taken yet, then the rules for
// ending a child (record.StatusNotTakenYet, record.EndChildRule), which the architect's refusals
// over children still in the workflow and the retro-held notice carry. endChildrenFirst puts it
// before its sentence on asking the person (close_root's refusals,
// acceptanceHolds); the architect's WAITING_ON_CHILDREN refusal (waitingRefusal) and
// retroHeldNotice end with it. The notices over open children end a child by childrenLeave
// instead.
const endChildWords = record.StatusNotTakenYet + " " + record.EndChildRule

// endRootWords is who ends a root whose merge moves nothing, a merge into another issue's branch
// (record.PullRequest.MergedIntoIssueBase): the end of the notice of that merge
// (otherIssueBaseReason) and of a carried root's task in merging (writeCarriedPhase). A merge into
// a join branch ends with joinMergeWords instead.
const endRootWords = "A person closes the root issue. `close_root` refuses it once its phase has started."

// joinMergeWords is what a merge into a join branch, the issue's own, a task's or another issue's,
// means for the issue's end: its change is on no base of the issue, so the merge ends nothing, and
// only a later merge that carries the task's branch to the default branch takes the change there.
// It ends the notice of that merge (otherIssueBaseReason), a carried root's task in merging
// (writeCarriedPhase) and the retro beside such a merge (retroStackedMergeTask), in place of the
// words that end a root or a child.
const joinMergeWords = "This change is on no base of the issue, so do not end the issue for this merge: the change reaches the default branch only by a later merge that carries the task's branch to the default branch."

// mergeEnding is how the words of a merge that moves no phase end: the notice of that merge
// (otherIssueBaseReason) and a carried root's task in merging after it (writeCarriedPhase) both
// end by it (mergeEndingOf, words).
type mergeEnding int

const (
	// endChild: a child's architect ends it with its own status write (endChildWords).
	endChild mergeEnding = iota
	// endRoot: a person closes the root (endRootWords).
	endRoot
	// noEndJoin: the merge put the change on a join branch, no base of the issue, so the issue is
	// not to be ended for it (joinMergeWords).
	noEndJoin
)

// mergeEndingOf is the ending of the words of a merge into base of a root (root) or a child:
// noEndJoin for a join branch (claim.JoinedBranch), else endRoot or endChild.
func mergeEndingOf(base string, root bool) mergeEnding {
	switch {
	case claim.JoinedBranch(base) != base:
		return noEndJoin
	case root:
		return endRoot
	}
	return endChild
}

// words is the sentence the ending is said with.
func (m mergeEnding) words() string {
	switch m {
	case noEndJoin:
		return joinMergeWords
	case endRoot:
		return endRootWords
	}
	return endChildWords
}

// childrenLeave is what the awaiting-children notice (awaitingChildrenNotice) and the
// children-first notice (ChildrenFirstNotice) say of ending a child: a child of another project is
// not the architect's to release or end (otherProjectChild), and a released child and an
// unreleased one leave by the architect's own status write, by the rules for ending a child
// (record.EndChildRule).
const childrenLeave = otherProjectChild + " A child you released and a child you did not release leave by the same status write. " + record.EndChildRule

// otherProjectChild is what each text that tells a parent's architect to release and run each
// open Dispatch child says of a child of another project, which counts as an open child of the
// parent though no act of the parent's tree moves it: the children-first and the awaiting-children
// notices (childrenLeave), the close's refusal over an open Dispatch child and
// the retro-held notice of a parent such a child holds (acceptanceHolds),
// the WAITING_ON_CHILDREN refusal (waitingRefusal).
const otherProjectChild = "A child of another project is not yours to release or end: it runs as the top of a tree of its own, in its own project, " +
	"once it has the legion label, and its own architect or a person moves it."

// The three holds on an issue's acceptance (the workflow core's sign_off) and on a root's close (closeRoot) after the
// work under it, by their refusal codes, in the order the daemon answers them when more than one
// holds (dispatch://INFRA-3320, R8).
const (
	signOffChildInWorkflow = "SIGNOFF_CHILD_IN_WORKFLOW"
	signOffRestingRoot     = "SIGNOFF_RESTING_ROOT_IN_WORKFLOW"
	signOffChildOpen       = "SIGNOFF_CHILD_OPEN"
)

// acceptanceHold is the first of the three holds that holds an issue's acceptance or its close
// (acceptanceHeld): its refusal code, "" for none, and the issues it names, each as the refusal
// names it.
type acceptanceHold struct {
	code  string
	names string
}

// The words each hold acceptanceHeld answers names its issues with: the clause every text that
// names the issues of a hold reads before them (holdTexts.holding, and its refusals).
const (
	beneathHolding   = "these issues beneath it are still in the workflow"
	restingHolding   = "these roots that rest on its approval are still in the workflow"
	openChildHolding = "these Dispatch children of it are open"
)

// holding is what holds the issue h holds, in the words the refusals of h use, followed by each
// issue h names: "these issues beneath it are still in the workflow: LEGION-209". The retro-held
// notice (retroHeldNotice), the refusal of a release of that hold and the reason beside a todo
// set back on a held root (heldParentWait) read it.
func (h acceptanceHold) holding() string {
	return acceptanceHolds[h.code].holding + ": " + h.names
}

// The sentences that more than one text of the holds acceptanceHeld answers says
// (acceptanceHolds), whose two readers are close_root's refusal and the retro-held notice:
// restingAfter, a format of the issue's key, the start of why a resting root holds the issue, which
// each of the two ends in its own words; restingTreeMover, who moves a resting root; and
// ownTreeChildMover, who moves a child that runs as a tree of its own.
const (
	restingAfter      = "The design-gate step of each rests on an approval of %[1]s, so %[1]s"
	restingTreeMover  = "Each is a tree of its own: its own architect, or a person, moves it."
	ownTreeChildMover = "A child that runs as a tree of its own is moved by its own architect or a person."
)

// architectAct is an act a hold on an issue refuses, named as the request that makes it names it:
// the close of a root (closeRoot), which an acceptance hold refuses (acceptanceHold.refusal), and
// the owner's stop of a task (taskStopped), which a parent's wait on its children refuses
// (waitingRefusal). The owner's sign-off is the workflow core's to refuse (its sign_off event), and
// so is the move back (its backward event).
type architectAct string

const (
	actCloseRoot architectAct = "close_root"
	actStopTask  architectAct = "stop_task"
)

// holdTexts is what one hold acceptanceHeld answers says wherever it is named. holding is the
// clause every text that names the hold's issues reads before them (acceptanceHold.holding).
// close is close_root's refusal text for the hold (acceptanceHold.refusal): a format of the
// issue's key (%[1]s) and the names the hold carries (%[2]s); the two holds over children end with
// endChildrenFirst's words, which carry no formatting verb. retro is what the retro-held notice of a
// parent the hold holds before its retro tells the owner to do about its issues (retroHeldNotice),
// a format of the parent's key (%[1]s) that the notice's own format carries, and childRules says
// that notice ends with the rules for ending a child (endChildWords).
type holdTexts struct {
	holding    string
	close      string
	retro      string
	childRules bool
}

// refusal is close_root's refusal of the issue key that h makes, and false where h holds nothing:
// the hold's own code with its close text (acceptanceHolds). A hold the table names no close text
// of refuses the close all the same, with its code and the issues it names, so no hold lets a close
// through for want of its words.
func (h acceptanceHold) refusal(key string) (intake.Result, bool) {
	if h.code == "" {
		return intake.Result{}, false
	}
	text := acceptanceHolds[h.code].close
	if text == "" {
		return refused(h.code, fmt.Sprintf("%s is held by %s, which names %s, so this %s changed nothing", key, h.code, h.names, actCloseRoot)), true
	}
<<<<<<< HEAD
	return refused(h.code, fmt.Sprintf(text, key, h.names)), true
||||||| merged common ancestors
	return refused(h.code, fmt.Sprintf(text, key, h.names, back)), true
}

// heldAcceptanceBack is the words a sign-off's refusal over children adds to the start a parent
// held in accepting goes back to once no child under it is open: the first step of w, the walk of
// its run, after the implementer's (record.ReturnStep), so ", a held acceptance as testing" on
// today's line, and nothing on a walk with no step between the implementer's and the owner's
// acceptance, where it goes back to accepting, the start it held.
func heldAcceptanceBack(w Walk) string {
	if back := record.ReturnStep(w.steps(), phase.Accepting); back != phase.Accepting {
		return ", a held acceptance as " + string(back)
	}
	return ""
=======
	return refused(h.code, fmt.Sprintf(text, key, h.names, back)), true
}

// heldAcceptanceBack is the words a sign-off's refusal over children adds to the start a parent
// held in accepting goes back to once no child under it is open: the step the return out of
// awaiting_children takes from the acceptance w's task stands at (Walk.returnPlace), so ", a held
// acceptance as testing" on today's line, and nothing where that return is to accepting, the start
// it held: an acceptance with no step between it and the implementer's, or one before the
// implementer's, as a task's first acceptance can be.
func heldAcceptanceBack(w Walk) string {
	if _, back, past := w.returnPlace(phase.Accepting); past && back != phase.Accepting {
		return ", a held acceptance as " + string(back)
	}
	return ""
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
}

// acceptanceHeld reads the three holds on issue's acceptance and on its close, in R8's order, and
// answers the first that holds; each later one is read only when the one before it holds nothing.
// First, an issue beneath it in its own tree whose work has still to happen (record.WorkBeneath,
// SIGNOFF_CHILD_IN_WORKFLOW): a child in verifying has merged its work and holds no acceptance
// (D10), though close_root, which ends the tree, refuses on it first (OpenBeneath). Then a root
// of any tree whose design-gate step rests on its approval and is still in the workflow
// (record.RestingRoots, SIGNOFF_RESTING_ROOT_IN_WORKFLOW): the checks
// of the issues under an ancestor prove its requirements together, so it is accepted only after
// them. Then a Dispatch child of it that is still open, one that runs as a tree of its own included
// (childrenOpen, SIGNOFF_CHILD_OPEN). A root that rests on the issue's approval and is a Dispatch
// child of it is named by the second, as it holds there first. It is the engine's statement of the
// rule for the close of a root (closeRoot) and the retro of a parent that no sign-off accepts,
// which it holds (retroHeld) and releases (StartHeldRetro); the workflow core reads the same holds
// from the issue's Beneath, Resting and OpenChildren for the sign-off (its acceptanceHoldOf).
func (e *Engine) acceptanceHeld(ctx context.Context, tx pgx.Tx, issue record.Issue) (acceptanceHold, error) {
	members, err := e.treeMembers(ctx, tx, issue)
	if err != nil {
		return acceptanceHold{}, err
	}
	return e.acceptanceHeldOver(ctx, tx, issue, members)
}

// acceptanceHeldOver is acceptanceHeld over the members of issue's tree its caller already read
// (treeMembers), so a caller that reads them for a rule of its own, as closeRootRefusal does for
// the issues beneath a root (record.OpenBeneath), reads the tree once.
func (e *Engine) acceptanceHeldOver(ctx context.Context, tx pgx.Tx, issue record.Issue, members []record.Issue) (acceptanceHold, error) {
	if open := record.WorkBeneath(issue, members); len(open) > 0 {
		return acceptanceHold{code: signOffChildInWorkflow, names: strings.Join(open, ", ")}, nil
	}
	resting, err := record.RestingRoots(ctx, tx, e.store, issue.Key)
	if err != nil {
		return acceptanceHold{}, err
	}
	if len(resting) > 0 {
		return acceptanceHold{code: signOffRestingRoot, names: restingNames(resting)}, nil
	}
	children, err := e.childrenOpen(ctx, tx, issue, members)
	if err != nil || len(children) == 0 {
		return acceptanceHold{}, err
	}
	return acceptanceHold{code: signOffChildOpen, names: openChildNames(children)}, nil
}

// childrenOpen is each Dispatch child of issue that is still open (record.ChildOpen), with the
// status Dispatch shows it in, whether the daemon released it, and the issue above it its own
// blocked_by link names, in key order: what the daemon's mirror of Dispatch's issues shows under
// issue (Store.DispatchChildren), judged with the daemon's own record of each child, so a child
// that runs as a tree of its own is open while it is in the workflow there, and a child filed and
// never released is open until it is closed or in icebox. The judgement is the admission pass's
// own of every started parent (record.OpenChildWaits). members is issue's tree if the caller
// already read it for acceptance; otherwise the tree is read only if Dispatch has a child here.
func (e *Engine) childrenOpen(ctx context.Context, tx pgx.Tx, issue record.Issue, members []record.Issue) ([]record.OpenChild, error) {
	mirrored, err := e.store.DispatchChildren(ctx, tx, []string{issue.Key})
	if err != nil {
		return nil, err
	}
	rows := mirrored[issue.Key]
	if len(rows) == 0 {
		return nil, nil
	}
	if members == nil {
		if members, err = e.treeMembers(ctx, tx, issue); err != nil {
			return nil, err
		}
	}
	waits, err := record.OpenChildWaits(ctx, tx, e.store, e.cfg.Project, members, map[string][]record.DispatchIssueRow{issue.Key: rows}, nil)
	return waits[issue.Key].Open, err
}

// signOff is the architect's acceptance of the step before it, which the workflow core judges and
// applies (CoreEvents.SignOff, the core's sign_off event): refused by the core's judgement, or
// else the acceptance's sign-off written, which the core reads as the acceptance's completed row,
// and the task moved from accepting to its next step, or to merging, with the retro beside it,
// where the acceptance is the task's last step (the default steps), its role told the report of
// the step the owner accepted (the core's settleSignOffs, on every plan). A task whose first step
// is the acceptance accepts no step's report and tells none (the core's acceptedReport). Outside
// accepting it changes nothing and says so.
//
// The core refuses it while any issue beneath the one being accepted whose work has still to
// happen is in the workflow (record.WorkBeneath, the core's Beneath), with
// SIGNOFF_CHILD_IN_WORKFLOW naming them, since a parent is accepted only once the work of every
// issue beneath it has happened (dispatch://INFRA-980): a child that waits in verifying has merged
// its work and holds no sign-off (D10), though the issue's own close waits for it. It is accepted
// on a head that need not carry its children's merges, once each check a role runs has a pass at
// that head whose observed line names a base commit that carries every needed child's merge, and no
// base carries that merge before the child merges: accepted first, the parent would reach retro and
// the merge with no check of it run on its children's work, which is what dispatch://INFRA-980
// forbids. The acceptance was held this way once before (dispatch://INFRA-229) and the hold was
// taken off because a parent's approved pull request then waited outside the merge queue and went
// stale against its base. Now no phase of a parent starts while an open child stands under it, and
// the admission pass that sees one moves a parent in accepting to awaiting_children, where it holds
// no slot and from which it comes back as the first step of its walk after the implementer's,
// testing on today's line, whose round runs on its head merged with the base's tip once that tip
// carries the children's merges (dispatch://INFRA-3320 R9, R12). So the refusal is the backstop
// for a sign-off that comes before that pass, and the hold itself for a parent whose pull request
// has merged, which the wait leaves where it stands.
//
<<<<<<< HEAD
// Past that, the core refuses it while a root whose step rests on the issue's approval is still in
// the workflow (SIGNOFF_RESTING_ROOT_IN_WORKFLOW), and then while a Dispatch child of the issue is
// open (SIGNOFF_CHILD_OPEN), each naming what holds it, in that order (dispatch://INFRA-3320 R8):
// the issue's requirements are proved by the checks of the issues under it together, so it is
// accepted after them, before the admission pass that would move it. A parent that the wait has
// already moved stands in awaiting_children, no phase that sign_off acts on, and is refused with the
// wait's own code, naming its open children (R11). The wait is the issue's own and is read first,
// before any task; then the task: an issue no task of which stands at accepting is refused
// SIGNOFF_OUTSIDE_ACCEPTING, naming the issue's phase; a call naming no task while two or more
// stand there is refused TASK_REQUIRED, and one naming a task not at accepting, or any task of a
// run with no plan rows, TASK_NOT_AT_PHASE, each changing nothing. A task at accepting whose step
// waits for the join of its needs is refused SIGNOFF_JOIN_WAITING, before the holds, changing
// nothing, and is signed off once the join lands (LEGION, 2026-12-19 11:10:53Z). The judgement is
// the core's (signOffScope), which the sign_off route asks first in a read-only transaction of its
// own, before it writes anything in Dispatch (SignOffRefusal), and the core's event applies again.
||||||| merged common ancestors
// Past that, it is refused while a root whose step rests on the issue's approval is still in the
// workflow (SIGNOFF_RESTING_ROOT_IN_WORKFLOW), and then while a Dispatch child of the issue is open
// (SIGNOFF_CHILD_OPEN), each naming what holds it, in that order (acceptanceHeld,
// dispatch://INFRA-3320 R8): the issue's requirements are proved by the checks of the issues under
// it together, so it is accepted after them, before the admission pass that would move it. A
// parent that the wait has already moved stands in awaiting_children, no phase that sign_off acts
// on, and is refused with the wait's own code, naming its open children (waitingRefusal, R11).
// The judgement is SignOffRefusal's, which the sign_off route asks first in a read-only
// transaction of its own, before it writes anything in Dispatch.
//
// The wait is the issue's own and is read first, before any task: a parent in awaiting_children is
// refused with the wait's code whatever its tasks stand at. Then an issue no task of which stands
// at accepting is refused SIGNOFF_OUTSIDE_ACCEPTING, naming the issue's phase; a run with no plan
// rows stands at accepting only in that phase (actScope). The sign-off is of the task it names or
// the one task at accepting, read on that task's scope, whatever the plan's count
// of tasks; a call naming no task while two or more stand there is refused TASK_REQUIRED, and one
// naming a task not at accepting, or any task of a run with no plan rows, is refused
// TASK_NOT_AT_PHASE, each changing nothing. A task at accepting whose step waits for the join of its
// needs is refused SIGNOFF_JOIN_WAITING, changing nothing, and is signed off once the join lands
// (signOffRefusal).
=======
// Past that, it is refused while a root whose step rests on the issue's approval is still in the
// workflow (SIGNOFF_RESTING_ROOT_IN_WORKFLOW), and then while a Dispatch child of the issue is open
// (SIGNOFF_CHILD_OPEN), each naming what holds it, in that order (acceptanceHeld,
// dispatch://INFRA-3320 R8): the issue's requirements are proved by the checks of the issues under
// it together, so it is accepted after them, before the admission pass that would move it. A
// parent that the wait has already moved stands in awaiting_children, no phase that sign_off acts
// on, and is refused with the wait's own code, naming its open children (waitingRefusal, R11).
// The judgement is SignOffRefusal's, which the sign_off route asks first in a read-only
// transaction of its own, before it writes anything in Dispatch.
//
// The wait is the issue's own and is read first, before any task: a parent in awaiting_children is
// refused with the wait's code whatever its tasks stand at. Then an issue no task of which stands
// at accepting is refused SIGNOFF_OUTSIDE_ACCEPTING, naming the issue's phase; a run with no plan
// rows stands at accepting only in that phase (actScope). The sign-off is of the task it names or
// the one task at accepting, read on that task's scope, whatever the plan's count
// of tasks; a call naming no task while two or more stand there is refused TASK_REQUIRED, and one
// naming a task not at accepting, or any task of a run with no plan rows, is refused
// TASK_NOT_AT_PHASE, each changing nothing. The sign-off of an acceptance other than the one its
// task stands at is refused SIGNOFF_STALE_ENTRY, and one that names none, of a task with more than
// one acceptance, PLACE_REQUIRED (signOffPlaceRefusal). A task at accepting whose step waits for
// the join of its needs is refused SIGNOFF_JOIN_WAITING, changing nothing, and is signed off once
// the join lands (signOffRefusal).
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
func (e *Engine) signOff(ctx context.Context, tx pgx.Tx, fact intake.SignOff) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
<<<<<<< HEAD
	s, refusal, err := e.signOffScope(ctx, tx, *issue, fact.Task)
||||||| merged common ancestors
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return intake.Result{}, err
	}
	s, refusal, err := e.signOffRefusal(ctx, tx, *issue, stored, fact.Task)
=======
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return intake.Result{}, err
	}
	s, refusal, err := e.signOffRefusal(ctx, tx, *issue, stored, fact)
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
	if err != nil || refusal != nil {
		return intake.Result{Refusal: refusal}, err
	}
	pr, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil {
		return intake.Result{}, err
	}
	// A sign-off that accepts the issue is taken, so the acceptance its route sent is recorded: the
	// set-back of retro the route queued before its write, and any session's set-back of a retro,
	// which the acceptance now stands for, are dropped in this transaction (the API's queueSetBack),
	// so no release, an earlier one after a rollback included, writes them. A sign-off its plan moves
	// to a later step accepts nothing and keeps them: a session's retro is still set back.
	if signOffAccepts(s, pr) {
		if err := e.store.DropSetBacksOver(ctx, tx, s.issue.Key, PhaseStatus(phase.Retro)); err != nil {
			return intake.Result{}, err
		}
	}
<<<<<<< HEAD
	// The core's sign_off event writes the acceptance's sign-off (the adapter's Save, through
	// MarkSignedOff, keeping a generation's first moment), which the move into merging this sign-off
	// owes takes (followsSignOff), wherever it comes: the next move, one past later steps, or a held
	// parent's release. The core moves the task on with its sign-off pass, on every plan.
	refusal, err = e.coreEvents.SignOff(ctx, tx, s.issue.Key, "sign_off:"+s.issue.Key, fact.Task)
	return intake.Result{Refusal: refusal}, err
||||||| merged common ancestors
	// The move into merging this sign-off owes takes the obligation (followsSignOff), wherever it
	// comes: the next move, one past later steps, or a held parent's release. The obligation keeps
	// this fact's moment, which the workflow core reads as the moment the acceptance step's work
	// completed (the adapter's rows), at the acceptance's place (acceptedReport).
	if err := e.store.MarkSignedOff(ctx, tx, s.taskID, place, e.now()); err != nil {
		return intake.Result{}, err
	}
	return intake.Result{}, e.transition(ctx, tx, s, TriggerSignOff, record.TaskPlace{}, report, pr, "")
=======
	// The move into merging this sign-off owes takes the obligation (followsSignOff), wherever it
	// comes: the next move, one past later steps, or a held parent's release. The obligation keeps
	// this fact's moment, which the workflow core reads as the moment the acceptance step's work
	// completed. Each sign-off marks the acceptance the task stands at, even when it has two.
	if err := e.store.MarkSignedOff(ctx, tx, s.taskID, place, e.now()); err != nil {
		return intake.Result{}, err
	}
	return intake.Result{}, e.transition(ctx, tx, s, TriggerSignOff, record.TaskPlace{}, report, pr, "")
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
}

<<<<<<< HEAD
// signOffScope is the workflow core's judgement of the owner's sign-off of task, "" where the call
// names none, on issue as the record holds it in tx (CoreEvents.JudgeSignOff, read and never
// written), and where nothing refuses it the scope of the task the sign-off accepts.
func (e *Engine) signOffScope(ctx context.Context, tx pgx.Tx, issue record.Issue, task string) (TaskScope, *intake.Refusal, error) {
	refusal, accepted, err := e.coreEvents.JudgeSignOff(ctx, tx, issue.Key, task)
	if refusal != nil && refusal.Code == "SIGNOFF_JOIN_WAITING" {
		if task == "" {
			stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
			if err != nil {
				return TaskScope{}, nil, err
			}
			if s, ok, _ := actScopeWith(issue, stored, "", phase.Accepting); ok {
				task = s.walk.Task
			}
		}
		e.logOnCommit(ctx, "workflow: refused a sign-off of a task that waits for the join of its needs",
			"issue", issue.Key, "tree", issue.Tree, "task", task, "code", refusal.Code)
	}
	if err != nil || refusal != nil {
		return TaskScope{}, refusal, err
	}
	s, err := e.scopeOf(ctx, tx, issue, accepted)
	return s, nil, err
}

func (e *Engine) acceptedReport(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk) (record.PhaseRow, bool, error) {
	place, ok := w.PlaceOf(phase.Accepting)
||||||| merged common ancestors
// acceptedReport is the place of the owner's acceptance on w, the walk of issue's run, the report
// it accepts, and whether a step stands before the acceptance (acceptedRoleOn): the phases row of
// the accepted step's role, or, where the acceptance is the task's first step, a row of no role
// stamped with the issue alone, so the next step is told no report. A line that holds no
// acceptance is an error, never a first step: the caller's task stands at accepting, so such a line
// is a broken record, and a sign-off marked at no place binds no move.
func (e *Engine) acceptedReport(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk) (record.TaskPlace, record.PhaseRow, bool, error) {
	place, ok := w.PlaceOf(phase.Accepting)
=======
// acceptedReport reads the task's current acceptance and its preceding step's report. If this
// is the task's first step, it returns an issue-only row and false: there is no previous report.
// A task that does not stand at an acceptance is an error.
func (e *Engine) acceptedReport(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk) (record.TaskPlace, record.PhaseRow, bool, error) {
	place, ok := w.placeIn(phase.Accepting)
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
	if !ok {
<<<<<<< HEAD
		return record.PhaseRow{}, false, fmt.Errorf("accept %s: task %s of its line %v has no acceptance", issue.Key, w.Task, w.Line)
||||||| merged common ancestors
		return record.TaskPlace{}, record.PhaseRow{}, false, fmt.Errorf("accept %s: task %s of its line %v has no acceptance", issue.Key, w.Task, w.Line)
=======
		return record.TaskPlace{}, record.PhaseRow{}, false, fmt.Errorf("accept %s: task %s of its line %v stands at no acceptance", issue.Key, w.Task, w.Line)
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
	}
	accepted, ok := acceptedRoleOn(w, place)
	if !ok {
		return record.PhaseRow{Issue: issue.Key}, false, nil
	}
	report, err := e.phaseRowOn(ctx, tx, issue, w, accepted)
	return report, true, err
}

// acceptedRoleOn reads the preceding step's role by position, not type. A first-step acceptance
// has no preceding role. On the default walk without plan rows, the reviewer precedes acceptance.
func acceptedRoleOn(w Walk, place record.TaskPlace) (claim.Role, bool) {
	if place.Kind != record.PlaceStep || place.Position < 2 || place.Position > len(w.Steps)+1 {
		return "", false
	}
	return claim.Role(w.Steps[place.Position-2].Role), true
}

// SignOffRefusal is the refusal the architect's sign_off fact meets as the daemon records its
// issue now, nil where the sign-off is taken: the fences every architect's request meets
// (requestRefusal: the tree's architect, the generation and the run of accepting the route read),
// then the hold of an issue for its plan's unrecorded needs (sinksHeldCallOn, on the plan it reads
// for the hold), as the fact meets them in the same order (Engine.apply), then the workflow core's
// judgement of the sign-off (signOffScope), read and never written, so the
// sign_off route judges a sign-off in a read-only transaction before it writes anything in
// Dispatch, and the fact's sign_off event judges it again in its own. It judges the sign-off on the
// scope, walk and pull-request row (scopePullRequestRow) of the task the core accepts, as signOff
// moves it. accepts says whether the sign-off accepts the issue (signOffAccepts): only such a
// sign-off writes retro in Dispatch ahead of its fact, and one its plan moves to a later step writes
// nothing ahead, since its move's status row writes that step's status. An issue the daemon does not
// record is refused nothing and answers accepts, for the fact's handler to decide.
func (e *Engine) SignOffRefusal(ctx context.Context, tx pgx.Tx, fact intake.SignOff) (refusal *intake.Refusal, accepts bool, err error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return nil, err == nil, err
	}
	if refusal, err := e.requestRefusal(ctx, tx, fact); err != nil || refusal != nil {
		return refusal, false, err
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return nil, false, err
	}
	if refusal := e.sinksHeldCallOn(ctx, fact, *issue, stored); refusal != nil {
		return refusal, false, nil
	}
<<<<<<< HEAD
	s, refusal, err := e.signOffScope(ctx, tx, *issue, fact.Task)
||||||| merged common ancestors
	s, refusal, err := e.signOffRefusal(ctx, tx, *issue, stored, fact.Task)
=======
	s, refusal, err := e.signOffRefusal(ctx, tx, *issue, stored, fact)
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
	if err != nil || refusal != nil {
		return refusal, false, err
	}
	pr, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil {
		return nil, false, err
	}
	return nil, signOffAccepts(s, pr), nil
}

// signOffAccepts says whether the sign-off of s's task, the task the sign-off accepts, moves it
// into a phase that shows retro, the acceptance's status (PhaseStatus), by the row of its walk
// that transition takes from where the task stands (TaskScope.at), read with the snapshot
// transition reads it with (transitionSnapshot) and pr, that task's pull-request row the caller
// read (scopePullRequestRow). A plan can put the owner's acceptance before a tester's or a
// reviewer's step (plan's validate), and the sign-off then moves the issue to that step, which the
// daemon records as no acceptance.
func signOffAccepts(s TaskScope, pr *record.PullRequest) bool {
	at := s.at()
	row, ok := s.walk.row(at, TriggerSignOff, record.TaskPlace{}, transitionSnapshot(at, pr))
	return ok && PhaseStatus(row.To) == PhaseStatus(phase.Retro)
}

<<<<<<< HEAD
||||||| merged common ancestors
// signOffRefusal is SignOffRefusal of issue and stored, its plan in force at its generation, as the
// caller read them, and, where it refuses nothing, the scope of the task the sign-off accepts:
// task, the one the fact names, or, where it names none, the one task that stands at accepting
// (actScope, which refuses TASK_REQUIRED where two or more do, and TASK_NOT_AT_PHASE for a named
// task elsewhere or any task of a run with no plan rows), whose standing the holds are read on.
// The wait's refusal reads the walk of the task the issue stands in on stored (standingScopeOn).
// A task that stands at accepting while its step waits for the join of
// its needs (record.StepWaitJoin: the first start of an acceptance-first task, which moveTask puts
// there, and the rejoin of a task that implements nothing after a need passed again, which the
// workflow core's rejoinAttester puts at its first attesting place: the acceptance never attests
// (record.AttestingStep), so the rejoin lands there only through firstAttesting's place 1 on a line
// with no attesting step, where the acceptance is the first step)
// is refused SIGNOFF_JOIN_WAITING before the holds, changing nothing and writing no sign-off mark:
// the move would clear the wait (moveTask), so the join's row would finish without acting and the
// merge and the retro would start on a branch that never took the needs' work. The owner signs
// it off once the join lands (LEGION, 2026-12-19 11:10:53Z). Each such refusal writes one log line
// naming the issue and the task once its transaction commits, the route's read-only judgement or
// the fact's, so the refused calls can be counted.
func (e *Engine) signOffRefusal(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, task string) (TaskScope, *intake.Refusal, error) {
	if issue.Phase == phase.AwaitingChildren {
		standing, err := standingScopeOn(issue, stored)
		waiting, err := scopeWithRunResult(ctx, e.store, tx, standing, err)
		if err != nil {
			return TaskScope{}, nil, err
		}
		result, err := e.waitingRefusal(ctx, tx, issue, waiting.walk, actSignOff, claim.RoleArchitect)
		return TaskScope{}, result.Refusal, err
	}
	s, ok, refusal, err := e.actScope(ctx, tx, issue, stored, task, phase.Accepting)
	if err != nil || refusal != nil {
		return TaskScope{}, refusal, err
	}
	if !ok {
		return TaskScope{}, refused("SIGNOFF_OUTSIDE_ACCEPTING", fmt.Sprintf("%s is in phase %s, not accepting; this sign-off changed nothing", issue.Key, issue.Phase)).Refusal, nil
	}
	if s.walk.Wait == record.StepWaitJoin {
		e.logOnCommit(ctx, "workflow: refused a sign-off of a task that waits for the join of its needs",
			"issue", s.issue.Key, "tree", s.issue.Tree, "task", s.walk.Task, "code", "SIGNOFF_JOIN_WAITING")
		return TaskScope{}, refused("SIGNOFF_JOIN_WAITING", fmt.Sprintf("task %s of %s stands at accepting, and the task waits for the join of its needs; sign it off once that join lands; this sign-off changed nothing",
			s.walk.Task, s.issue.Key)).Refusal, nil
	}
	held, err := e.acceptanceHeld(ctx, tx, s.issue)
	if err != nil {
		return TaskScope{}, nil, err
	}
	if held.code != "" {
		refusal, _ := held.refusal(actSignOff, s.issue.Key, heldAcceptanceBack(s.walk))
		return TaskScope{}, refusal.Refusal, nil
	}
	return s, nil, nil
}

=======
// signOffRefusal is SignOffRefusal of issue and stored, its plan in force at its generation, as the
// caller read them, and, where it refuses nothing, the scope of the task fact accepts: the task
// it names, or, where it names none, the one task that stands at accepting (actScope, which
// refuses TASK_REQUIRED where two or more do, and TASK_NOT_AT_PHASE for a named task elsewhere or
// any task of a run with no plan rows), whose standing the holds are read on. The acceptance it
// names is judged on that task first (signOffPlaceRefusal).
// The wait's refusal reads the walk of the task the issue stands in on stored (standingScopeOn).
// A task that stands at accepting while its step waits for the join of
// its needs (record.StepWaitJoin: the first start of an acceptance-first task, which moveTask puts
// there, and the rejoin of a task that implements nothing after a need passed again, which the
// workflow core's rejoinAttester puts at its first attesting place: the acceptance never attests
// (record.AttestingStep), so the rejoin lands there only through firstAttesting's place 1 on a line
// with no attesting step, where the acceptance is the first step)
// is refused SIGNOFF_JOIN_WAITING before the holds, changing nothing and writing no sign-off mark:
// the move would clear the wait (moveTask), so the join's row would finish without acting and the
// merge and the retro would start on a branch that never took the needs' work. The owner signs
// it off once the join lands (LEGION, 2026-12-19 11:10:53Z). Each such refusal writes one log line
// naming the issue and the task once its transaction commits, the route's read-only judgement or
// the fact's, so the refused calls can be counted.
func (e *Engine) signOffRefusal(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, fact intake.SignOff) (TaskScope, *intake.Refusal, error) {
	if issue.Phase == phase.AwaitingChildren {
		standing, err := standingScopeOn(issue, stored)
		waiting, err := scopeWithRunResult(ctx, e.store, tx, standing, err)
		if err != nil {
			return TaskScope{}, nil, err
		}
		result, err := e.waitingRefusal(ctx, tx, issue, waiting.walk, actSignOff, claim.RoleArchitect)
		return TaskScope{}, result.Refusal, err
	}
	s, ok, refusal, err := e.actScope(ctx, tx, issue, stored, fact.Task, phase.Accepting)
	if err != nil || refusal != nil {
		return TaskScope{}, refusal, err
	}
	if !ok {
		return TaskScope{}, refused("SIGNOFF_OUTSIDE_ACCEPTING", fmt.Sprintf("%s is in phase %s, not accepting; this sign-off changed nothing", issue.Key, issue.Phase)).Refusal, nil
	}
	if refusal := signOffPlaceRefusal(s.walk, fact); refusal != nil {
		return TaskScope{}, refusal, nil
	}
	if s.walk.Wait == record.StepWaitJoin {
		e.logOnCommit(ctx, "workflow: refused a sign-off of a task that waits for the join of its needs",
			"issue", s.issue.Key, "tree", s.issue.Tree, "task", s.walk.Task, "code", "SIGNOFF_JOIN_WAITING")
		return TaskScope{}, refused("SIGNOFF_JOIN_WAITING", fmt.Sprintf("task %s of %s stands at accepting, and the task waits for the join of its needs; sign it off once that join lands; this sign-off changed nothing",
			s.walk.Task, s.issue.Key)).Refusal, nil
	}
	held, err := e.acceptanceHeld(ctx, tx, s.issue)
	if err != nil {
		return TaskScope{}, nil, err
	}
	if held.code != "" {
		refusal, _ := held.refusal(actSignOff, s.issue.Key, heldAcceptanceBack(s.walk))
		return TaskScope{}, refusal.Refusal, nil
	}
	return s, nil, nil
}

// One architect grant spans every acceptance, and an acceptance may have no open run.
// Only the place of the request distinguishes a sign-off sent again at a later acceptance.
func signOffPlaceRefusal(w Walk, fact intake.SignOff) *intake.Refusal {
	at, _ := w.placeIn(phase.Accepting)
	if fact.Place != 0 {
		if at.Kind != record.PlaceStep || at.Position != fact.Place {
			return fact.PlaceStale(w.Task, at.Position)
		}
		return nil
	}
	var firstTwo [2]int
	places := firstTwo[:0]
	for i, p := range w.Line {
		if p == phase.Accepting {
			places = append(places, i+1)
		}
	}
	if len(places) > 1 {
		return fact.PlaceRequired(w.Task, places, at.Position)
	}
	return nil
}

>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
// holdBeforeRetro is the move of a parent into to, its retro, by the pass of its task's last step
// or by a move back out of merging (TriggerBackward), on a task whose last step is not the owner's
// acceptance while held, the first of the three holds on its acceptance, holds it (retroHeld): the
// task moves to its retro's place and the issue stands in held for its children
// (record.HoldForChildren) instead. The hold writes no status, since held has none, starts no
// retro, which starts once none of the three holds it (StartHeldRetro), and keeps the last step's
// handoff for the retro's task, which no clear of a handoff takes. The architect is told the move
// and the hold, naming what holds the parent and the move that entered the hold (tellRetroHeld,
// trigger). The hold asks
// nothing of the merge forward: the retro is where the merge comes next
// (classify.MergeComesNext), where a move asks nothing (mergeForwardOnEntry). An ask made in
// implementing stays on the record, neither the hold nor its release (StartHeldRetro) asks it
// again, and the move into merging asks the merger. On the line of the retro beside the merge, to
// is merging, which the pass of the last step moves into: the task moves to its merge's place, the
// hold is from merging, and the parent is held before its merge and its retro, which its release
// starts together (StartHeldRetro).
func (e *Engine) holdBeforeRetro(ctx context.Context, tx pgx.Tx, s TaskScope, trigger TriggerKind, to phase.Phase, place record.TaskPlace,
	handoff record.PhaseRow, pr *record.PullRequest, reason string, held acceptanceHold, ended claim.Role) error {
	from, _, err := e.arrive(ctx, tx, &s, trigger, to, place, &record.Hold{Reason: record.HoldForChildren}, handoff, pr, reason)
	if err != nil {
		return err
	}
	issue, w := s.issue, s.walk
	e.logOnCommit(ctx, "workflow: a parent is held before its retro", "issue", issue.Key, "tree", issue.Tree,
		"task", w.Task, "hold", held.code, "holding", held.names)
	if err := e.notice(ctx, tx, issue.Key, noticeFor(trigger, issue, from, to, handoff, reason, ended)); err != nil {
		return err
	}
	return e.tellRetroHeld(ctx, tx, issue, w, held, trigger)
}
