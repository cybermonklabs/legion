package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/childwait"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// endChildrenFirst explains which moves can resolve an open child's refusal of a close.
func endChildrenFirst(hold string) string {
	return endChildWords + " When a child can neither finish nor take one of these moves, ask the person. Hold the " + hold + " until they answer."
}

// endChildWords are shared by close refusals and the architect's refusal while a task waits.
// Notices over open children use childrenLeave instead.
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
// notices (childrenLeave), the close's refusal and the WAITING_ON_CHILDREN refusal.
const otherProjectChild = "A child of another project is not yours to release or end: it runs as the top of a tree of its own, in its own project, " +
	"once it has the legion label, and its own architect or a person moves it."

const (
	signOffChildInWorkflow = "SIGNOFF_CHILD_IN_WORKFLOW"
	signOffChildOpen       = "SIGNOFF_CHILD_OPEN"
)

// architectAct names an operation that a child wait can refuse.
type architectAct string

const actStopTask architectAct = "stop_task"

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

// completionChildren reads the open children and the work beneath issue that hold its saved retro
// or merge start, in their one order (record.ChildrenAndBeneath), for the reconcile of that wait
// (terminalChildren).
func (e *Engine) completionChildren(ctx context.Context, tx pgx.Tx, issue record.Issue) ([]record.OpenChild, error) {
	members, err := e.treeMembers(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	open, err := e.childrenOpen(ctx, tx, issue, members)
	if err != nil {
		return nil, err
	}
	return record.ChildrenAndBeneath(open, record.WorkBeneath(issue, members)), nil
}

// terminalChildren reads the default integration task's child input. Explicit tasks and a
// merge already made have no such input.
func (e *Engine) terminalChildren(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest) ([]record.OpenChild, error) {
	if !childwait.Hold(s.plan.Explicit(), record.IssueMerged(pr)) {
		return nil, nil
	}
	return e.completionChildren(ctx, tx, s.issue)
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
// An unbound child can hold the default task's sign-off, but it does not move the task to
// awaiting_children after acceptance has started. SignOffRefusal asks the core before the route
// writes in Dispatch.
func (e *Engine) signOff(ctx context.Context, tx pgx.Tx, fact intake.SignOff) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	s, refusal, err := e.signOffScope(ctx, tx, *issue, fact.Task)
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
	// The core's sign_off event writes the acceptance's sign-off (the adapter's Save, through
	// MarkSignedOff, keeping a generation's first moment), which the move into merging this sign-off
	// owes takes (followsSignOff). The core moves the task on with its sign-off pass, on every plan.
	refusal, err = e.coreEvents.SignOff(ctx, tx, s.issue.Key, "sign_off:"+s.issue.Key, fact.Task)
	return intake.Result{Refusal: refusal}, err
}

// signOffScope is the workflow core's judgement of the owner's sign-off of task, "" where the call
// names none, on issue as the record holds it in tx (CoreEvents.JudgeSignOff, read and never
// written), and where nothing refuses it the scope of the task the sign-off accepts. Each refusal
// of a task whose step waits for the join of its needs (SIGNOFF_JOIN_WAITING) writes one log line
// naming the issue and the task the core judged once its transaction commits, the route's
// read-only judgement or the fact's, so the refused calls can be counted.
func (e *Engine) signOffScope(ctx context.Context, tx pgx.Tx, issue record.Issue, task string) (TaskScope, *intake.Refusal, error) {
	refusal, judged, err := e.coreEvents.JudgeSignOff(ctx, tx, issue.Key, task)
	if err != nil {
		return TaskScope{}, nil, err
	}
	if refusal != nil {
		if refusal.Code == "SIGNOFF_JOIN_WAITING" {
			e.logOnCommit(ctx, "workflow: refused a sign-off of a task that waits for the join of its needs",
				"issue", issue.Key, "tree", issue.Tree, "task", judged, "code", refusal.Code)
		}
		return TaskScope{}, refusal, nil
	}
	s, err := e.scopeOf(ctx, tx, issue, judged)
	return s, nil, err
}

// SignOffRefusal is the refusal the architect's sign_off fact meets as the daemon records its
// issue now, nil where the sign-off is taken: the fences every architect's request meets
// (requestRefusal: the tree's architect, the generation and the run of accepting the route read),
// then the hold of an issue for its plan's unrecorded needs (sinksHeldCallOn), as the fact meets
// them in the same order (Engine.apply), then the workflow core's judgement of the sign-off
// (signOffScope), read and never written, so the sign_off route judges a sign-off in a read-only
// transaction before it writes anything in Dispatch, and the fact's sign_off event judges it again
// in its own. It judges the sign-off on the scope, walk and pull-request row (scopePullRequestRow)
// of the task the core accepts, as signOff moves it. accepts says whether the sign-off accepts the
// issue (signOffAccepts): only such a sign-off writes retro in Dispatch ahead of its fact, and one
// its plan moves to a later step writes nothing ahead, since its move's status row writes that
// step's status. An issue the daemon does not record is refused nothing and answers accepts, for
// the fact's handler to decide.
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
	s, refusal, err := e.signOffScope(ctx, tx, *issue, fact.Task)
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
