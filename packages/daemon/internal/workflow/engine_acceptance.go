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

// endChildrenFirst is what the refusals over children, sign_off's and close_root's while an issue
// beneath is still in the workflow (one that waits in verifying refuses close_root's alone) or a
// Dispatch child is open (acceptanceHolds), tell the architect to do: how a child ends
// (record.EndChildRule), and what it holds meanwhile. hold is what the architect holds.
func endChildrenFirst(hold string) string {
	return endChildWords + " Hold the " + hold + " until each such child closes or the controller or a person moves it."
}

// endChildWords is the rule for how a child ends (record.EndChildRule), which the architect's
// refusals over children still in the workflow and the retro-held notice carry. endChildrenFirst
// puts it before what the architect holds (sign_off's and close_root's refusals,
// acceptanceHolds); the architect's WAITING_ON_CHILDREN refusal (waitingRefusal) and
// retroHeldNotice end with it. The notices over open children end with childrenLeave instead.
const endChildWords = record.EndChildRule

// endRootWords is who ends a root whose merge moves nothing, a merge into another issue's branch
// (record.MergedIntoIssueBranch): the end of the notice of that merge
// (otherIssueBaseReason) and of a carried root's task in merging (writeCarriedPhase).
const endRootWords = "A person closes the root issue. `close_root` refuses it once its phase has started."

// childrenLeave is what the awaiting-children notice (awaitingChildrenNotice) and the
// children-first notice (ChildrenFirstNotice) say of open children: a child of another project is
// not the architect's to start or end (otherProjectChild), a child that should run is set todo in
// Dispatch, and every child ends by the rule for ending a child (record.EndChildRule).
const childrenLeave = otherProjectChild + " Set each child that should run todo in Dispatch. " + record.EndChildRule

// otherProjectChild is what each text that tells a parent's architect to start and run each
// open Dispatch child says of a child of another project, which counts as an open child of the
// parent though no act of the parent's tree moves it: the children-first and the awaiting-children
// notices (childrenLeave), the sign-off's and the close's refusals over an open Dispatch child and
// the retro-held notice of a parent such a child holds (childrenAcceptedAfter, acceptanceHolds),
// the WAITING_ON_CHILDREN refusal (waitingRefusal).
const otherProjectChild = "A child of another project is not yours to set todo or end: it runs as the top of a tree of its own, in its own project, " +
	"once it has the legion label, and its own architect or a person moves it."

// The three holds on an issue's acceptance (signOff) and on a root's close (closeRoot) after the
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
// (acceptanceHolds): beneathAccepted, what a parent with issues beneath it is accepted after;
// restingAfter, a format of the issue's key, the start of why a resting root holds the issue,
// which restingAcceptedAfter (the sign-off's refusal and the retro-held notice) and the close's
// refusal end each in its own words; restingTreeMover, who moves a resting root; and
// childrenAcceptedAfter and ownTreeChildMover, what the sign-off's refusal over an open Dispatch
// child and the retro-held notice of a parent such a child holds tell the owner.
const (
	beneathAccepted       = "A parent is accepted only once no issue beneath it is still in the workflow and not in verifying"
	restingAfter          = "The design-gate step of each rests on an approval of %[1]s, so %[1]s"
	restingTreeMover      = "Each is a tree of its own: its own architect, or a person, moves it."
	restingAcceptedAfter  = restingAfter + " is accepted after them. " + restingTreeMover
	childrenAcceptedAfter = "A parent is accepted after its children, a child that runs as a tree of its own included: run each one to done, setting todo in Dispatch one that never ran. " + otherProjectChild
	ownTreeChildMover     = "A child that runs as a tree of its own is moved by its own architect or a person."
)

// architectAct is an act a hold on an issue refuses, named as the request that makes it names it:
// the sign-off (signOff) and the close of a root (closeRoot), which an acceptance hold refuses
// (acceptanceHold.refusal), and the move back (backward, an architect's or a worker's) and the
// owner's stop of a task (taskStopped), which a parent's wait on its children refuses with the
// sign-off (waitingRefusal).
type architectAct string

const (
	actSignOff      architectAct = "sign_off"
	actCloseRoot    architectAct = "close_root"
	actBackwardMove architectAct = "request_backward_move"
	actStopTask     architectAct = "stop_task"
)

// holdTexts is what one hold acceptanceHeld answers says wherever it is named. holding is the
// clause every text that names the hold's issues reads before them (acceptanceHold.holding).
// refusals is the refusal text of each act the hold refuses (acceptanceHold.refusal): a format of
// the issue's key (%[1]s) and the names the hold carries (%[2]s); the two holds over children end
// with endChildrenFirst's words, which carry no formatting verb. retro is what the retro-held
// notice of a parent the hold holds before its retro tells the owner to do about its issues
// (retroHeldNotice), a format of the parent's key (%[1]s) that the notice's own format carries,
// and childRules says that notice ends with the rules for ending a child (endChildWords).
type holdTexts struct {
	holding    string
	refusals   map[architectAct]string
	retro      string
	childRules bool
}

// refusal is the refusal of act on the issue key that h makes, and false where h holds nothing:
// the hold's own code with that act's text (acceptanceHolds). A hold the table names no text of
// for act refuses it all the same, with its code and the issues it names, so no hold lets a
// sign-off or a close through for want of its words.
func (h acceptanceHold) refusal(act architectAct, key string) (intake.Result, bool) {
	if h.code == "" {
		return intake.Result{}, false
	}
	text, ok := acceptanceHolds[h.code].refusals[act]
	if !ok {
		return refused(h.code, fmt.Sprintf("%s is held by %s, which names %s, so this %s changed nothing", key, h.code, h.names, act)), true
	}
	return refused(h.code, fmt.Sprintf(text, key, h.names)), true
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
// child of it is named by the second, as it holds there first. It is the one statement of the
// rule for the sign-off (signOff), the close of a root (closeRoot), and the retro of a parent that
// no sign-off accepts, which it holds (retroHeld) and releases (StartHeldRetro).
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
	if held, err := e.restingHeld(ctx, tx, issue); err != nil || held.code != "" {
		return held, err
	}
	children, err := e.childrenOpen(ctx, tx, issue, members)
	if err != nil || len(children) == 0 {
		return acceptanceHold{}, err
	}
	return acceptanceHold{code: signOffChildOpen, names: openChildNames(children)}, nil
}

// restingHeld is the hold of the roots whose design-gate step rests on issue's approval and that
// are still in the workflow (record.RestingRoots, SIGNOFF_RESTING_ROOT_IN_WORKFLOW).
func (e *Engine) restingHeld(ctx context.Context, tx pgx.Tx, issue record.Issue) (acceptanceHold, error) {
	resting, err := record.RestingRoots(ctx, tx, e.store, issue.Key)
	if err != nil || len(resting) == 0 {
		return acceptanceHold{}, err
	}
	return acceptanceHold{code: signOffRestingRoot, names: restingNames(resting)}, nil
}

// childrenOpen is each Dispatch child of issue that is still open (record.ChildOpen), with the
// status Dispatch shows it in, whether the daemon released it, and the issue above it its own
// blocked_by link names, in key order: what the daemon's mirror of Dispatch's issues shows under
// issue (Store.DispatchChildren), judged with the daemon's own record of each child, so a child
// that runs as a tree of its own is open while it is in the workflow there, and a child filed and
// never released is open until it is closed or in icebox. The judgement is the admission pass's
// own of every started parent (record.OpenChildWaits). members is issue's tree where the caller
// has read it already (acceptanceHeld), and nil for one to read it only when Dispatch shows a
// child under issue at all, which is what the guard on every phase start reads (childrenHolding).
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

// signOff is the architect's acceptance of the step before it: it moves the issue from accepting
// to the task's next step, or to merging, with the retro beside it, where the acceptance is the task's last step (the default
// steps), and starts that step's role told the report of the step the owner accepted: the handoff
// on the phases row of the role of the step before accepting, with the pull request. An issue with
// no plan rows walks today's line, where that step is the review, so its retro is told the
// review's handoff, as the approval told it before acceptance existed. Outside accepting it
// changes nothing and says so.
//
// It is refused while any issue beneath the one being accepted whose work has still to happen is
// in the workflow (record.WorkBeneath, through acceptanceHeld), with SIGNOFF_CHILD_IN_WORKFLOW
// naming them, since a parent is accepted only once the work of every issue beneath it has
// happened (dispatch://INFRA-980): a child that waits in verifying has merged its work and holds
// no sign-off (D10), though the issue's own close waits for it. It is accepted on a head
// that need not carry its children's merges, once each check a role runs has a pass at that head
// whose observed line names a base commit that carries every needed child's merge, and no base
// carries that merge before the child merges: accepted first, the parent would reach retro and the
// merge with no check of it run on its children's work, which is what dispatch://INFRA-980
// forbids. The acceptance was held this way once before (dispatch://INFRA-229) and the hold was
// taken off because a parent's approved pull request then waited outside the merge queue and went
// stale against its base. A parent held in accepting this way gives its admission slot back while
// its open children hold the sign-off (record.LineFacts.AcceptanceWaits), so a child can start.
//
// Past that, it is refused while a root whose step rests on the issue's approval is still in the
// workflow (SIGNOFF_RESTING_ROOT_IN_WORKFLOW), and then while a Dispatch child of the issue is open
// (SIGNOFF_CHILD_OPEN), each naming what holds it, in that order (acceptanceHeld,
// dispatch://INFRA-3320 R8): the issue's requirements are proved by the checks of the issues under
// it together, so it is accepted after them. An open child binds no task, so in a plan of several
// tasks neither children hold refuses a task's sign-off (signOffHeld). A parent in
// awaiting_children stands in no phase that sign_off acts on, and is refused with the wait's own
// code, naming its open children (waitingRefusal, R11). The judgement is SignOffRefusal's, which
// the sign_off route asks first in a read-only transaction of its own, before it writes anything
// in Dispatch.
//
// The wait is the issue's own and is read first, before any task: a parent in awaiting_children is
// refused with the wait's code whatever its tasks stand at. Then an issue no task of which stands
// at accepting is refused SIGNOFF_OUTSIDE_ACCEPTING, naming the issue's phase; a run with no plan
// rows stands at accepting only in that phase (actScope). The sign-off is of the task it names or
// the one task at accepting, read on that task's scope, whatever the plan's count
// of tasks; a call naming no task while two or more stand there is refused TASK_REQUIRED, and one
// naming a task not at accepting, or any task of a run with no plan rows, is refused
// TASK_NOT_AT_PHASE, each changing nothing.
func (e *Engine) signOff(ctx context.Context, tx pgx.Tx, fact intake.SignOff) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	s, refusal, err := e.signOffRefusal(ctx, tx, *issue, fact.Task)
	if err != nil || refusal != nil {
		return intake.Result{Refusal: refusal}, err
	}
	view, w := s.issue, s.walk
	issue = &view
	report, err := e.acceptedReportOn(ctx, tx, *issue, w)
	if err != nil {
		return intake.Result{}, err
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
		if err := e.store.DropSetBacksOver(ctx, tx, issue.Key, PhaseStatus(phase.Retro)); err != nil {
			return intake.Result{}, err
		}
	}
	// The move into merging this sign-off owes takes the obligation (followsSignOff), wherever it
	// comes: the next move, one past later steps, or a held parent's release. The obligation keeps
	// this fact's moment, which the workflow core reads as the moment the acceptance step's work
	// completed (the adapter's rows).
	place, _ := w.PlaceOf(phase.Accepting)
	if err := e.store.MarkSignedOff(ctx, tx, s.taskID, place, e.now()); err != nil {
		return intake.Result{}, err
	}
	return intake.Result{}, e.transition(ctx, tx, s, TriggerSignOff, record.TaskPlace{}, report, pr, "")
}

// acceptedRoleOn is the role of the step the owner's acceptance of issue accepts on w, the walk of
// its run: the step before the acceptance's place on the task of w, by place and never by type, so
// the step after the sign-off reads the report the owner read. An issue with no plan rows walks
// today's line on today's steps (todaysWalk), where the review stands before accepting.
func acceptedRoleOn(issue record.Issue, w Walk) (claim.Role, error) {
	place, ok := w.PlaceOf(phase.Accepting)
	if !ok || place.Position < 2 {
		return "", fmt.Errorf("sign off %s: task %s of its line %v has no step before its acceptance", issue.Key, w.Task, w.Line)
	}
	return claim.Role(w.Steps[place.Position-2].Role), nil
}

// acceptedReportOn is the report of the step the owner's acceptance of issue accepts on w
// (acceptedRoleOn), and no report where the acceptance is its task's first step: in a task with no
// pull request it judges the issue against its goal, and accepts no step's work.
func (e *Engine) acceptedReportOn(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk) (record.PhaseRow, error) {
	if place, ok := w.PlaceOf(phase.Accepting); ok && place.Position == 1 {
		return record.PhaseRow{}, nil
	}
	accepted, err := acceptedRoleOn(issue, w)
	if err != nil {
		return record.PhaseRow{}, err
	}
	return e.phaseRowOn(ctx, tx, issue, w, accepted)
}

// SignOffRefusal is the refusal the architect's sign_off fact meets as the daemon records its
// issue now, nil where the sign-off is taken: the fences every architect's request meets
// (requestRefusal: the tree's architect, the generation and the run of accepting the route read),
// then every hold of signOff, read and never written, so the sign_off route judges a sign-off in a
// read-only transaction before it writes anything in Dispatch, and the fact judges it again in its
// own. It reads the task the fact names, or the one task at accepting (signOffRefusal), and judges
// the sign-off on that task's scope, walk and pull-request row (scopePullRequestRow), as signOff
// moves it. accepts says whether the sign-off accepts the issue (signOffAccepts): only such a
// sign-off writes retro in Dispatch ahead of its fact, and one its plan moves to a later step writes
// nothing ahead, since its transition's status row writes that step's status. An issue the daemon
// does not record is refused nothing and answers accepts, for the fact's handler to decide.
func (e *Engine) SignOffRefusal(ctx context.Context, tx pgx.Tx, fact intake.SignOff) (refusal *intake.Refusal, accepts bool, err error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return nil, err == nil, err
	}
	if refusal, err := e.requestRefusal(ctx, tx, fact); err != nil || refusal != nil {
		return refusal, false, err
	}
	s, refusal, err := e.signOffRefusal(ctx, tx, *issue, fact.Task)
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
	row, ok := s.walk.row(at, TriggerSignOff, record.TaskPlace{}, transitionSnapshot(s.walk, at, pr))
	return ok && PhaseStatus(row.To) == PhaseStatus(phase.Retro)
}

// signOffRefusal is SignOffRefusal of issue as the caller read it, and, where it refuses nothing,
// the scope of the task the sign-off accepts: task, the one the fact names, or, where it names
// none, the one task that stands at accepting (actScope, which refuses TASK_REQUIRED where two or
// more do, and TASK_NOT_AT_PHASE for a named task elsewhere or any task of a run with no plan
// rows), whose standing the holds are read on. The wait's refusal reads the walk of the task the issue
// stands in (standingScope).
func (e *Engine) signOffRefusal(ctx context.Context, tx pgx.Tx, issue record.Issue, task string) (TaskScope, *intake.Refusal, error) {
	if issue.Phase == phase.AwaitingChildren {
		waiting, err := e.standingScope(ctx, tx, issue)
		if err != nil {
			return TaskScope{}, nil, err
		}
		result, err := e.waitingRefusal(ctx, tx, issue, waiting.walk, actSignOff, claim.RoleArchitect)
		return TaskScope{}, result.Refusal, err
	}
	s, ok, refusal, err := e.actScope(ctx, tx, issue, task, phase.Accepting)
	if err != nil || refusal != nil {
		return TaskScope{}, refusal, err
	}
	if !ok {
		return TaskScope{}, refused("SIGNOFF_OUTSIDE_ACCEPTING", fmt.Sprintf("%s is in phase %s, not accepting; this sign-off changed nothing", issue.Key, issue.Phase)).Refusal, nil
	}
	held, err := e.signOffHeld(ctx, tx, s)
	if err != nil {
		return TaskScope{}, nil, err
	}
	if held.code != "" {
		refusal, _ := held.refusal(actSignOff, s.issue.Key)
		return TaskScope{}, refusal.Refusal, nil
	}
	return s, nil, nil
}

// signOffHeld is the hold on the owner's sign-off of s's task. An open child binds no task of its
// parent, so in a plan of several tasks (unboundChildrenHold) neither an issue beneath it nor an
// open Dispatch child holds one task's acceptance, and only the roots resting on its approval do;
// the parent's close still waits for its children (closeRootRefusal).
func (e *Engine) signOffHeld(ctx context.Context, tx pgx.Tx, s TaskScope) (acceptanceHold, error) {
	if unboundChildrenHold(s.plan) {
		return e.acceptanceHeld(ctx, tx, s.issue)
	}
	return e.restingHeld(ctx, tx, s.issue)
}

// holdBeforeRetro is the move of a parent into to, its retro, by the pass of its task's last step
// or by a move back out of merging (TriggerBackward), on a task whose last step is not the owner's
// acceptance while held, the first of the three holds on its acceptance, holds it (retroHeld): the
// task moves to its retro's place and the issue stands in held for its children
// (record.HoldForChildren) instead. The hold writes no status, since held has none, starts no
// retro, which starts once none of the three holds it (StartHeldRetro), and keeps the last step's
// handoff for the retro's task, which no clear of a handoff takes. The architect is told the move,
// for the move of a join the end of each of its steps (reports, endNotices), and the hold, naming
// what holds the parent and the move that entered the hold (tellRetroHeld, trigger). The hold asks
// nothing of the merge forward: the retro is where the merge comes next
// (classify.MergeComesNext), where a move asks nothing (mergeForwardOnEntry). An ask made in
// implementing stays on the record, neither the hold nor its release (StartHeldRetro) asks it
// again, and the move into merging asks the merger. On the line of the retro beside the merge, to
// is merging, which the pass of the last step moves into: the task moves to its merge's place, the
// hold is from merging, and the parent is held before its merge and its retro, which its release
// starts together (StartHeldRetro).
func (e *Engine) holdBeforeRetro(ctx context.Context, tx pgx.Tx, s TaskScope, trigger TriggerKind, to phase.Phase, place record.TaskPlace,
	handoff record.PhaseRow, pr *record.PullRequest, reason string, held acceptanceHold, ended claim.Role, reports []record.PhaseRow) error {
	from, _, err := e.arrive(ctx, tx, &s, trigger, to, place, &record.Hold{Reason: record.HoldForChildren}, handoff, pr, reason)
	if err != nil {
		return err
	}
	issue, w := s.issue, s.walk
	e.logOnCommit(ctx, "workflow: a parent is held before its retro", "issue", issue.Key, "tree", issue.Tree,
		"task", w.Task, "hold", held.code, "holding", held.names)
	for _, told := range endNotices(noticeFor(trigger, issue, from, to, handoff, reason, ended), w, from, reports) {
		if err := e.notice(ctx, tx, issue.Key, told); err != nil {
			return err
		}
	}
	return e.tellRetroHeld(ctx, tx, issue, w, held, trigger)
}
