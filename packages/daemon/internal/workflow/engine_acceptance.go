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

func endChildrenFirst(hold string) string {
	return endChildWords + " When a child can neither finish nor take one of these moves, ask the person. Hold the " + hold + " until they answer."
}

const endChildWords = record.StatusNotTakenYet + " " + record.EndChildRule

const endRootWords = "A person closes the root issue. `close_root` refuses it once its phase has started."

const joinMergeWords = "This change is on no base of the issue, so do not end the issue for this merge: the change reaches the default branch only by a later merge that carries the task's branch to the default branch."

type mergeEnding int

const (
	endChild mergeEnding = iota
	endRoot
	noEndJoin
)

func mergeEndingOf(base string, root bool) mergeEnding {
	switch {
	case claim.JoinedBranch(base) != base:
		return noEndJoin
	case root:
		return endRoot
	}
	return endChild
}

func (m mergeEnding) words() string {
	switch m {
	case noEndJoin:
		return joinMergeWords
	case endRoot:
		return endRootWords
	}
	return endChildWords
}

const childrenLeave = otherProjectChild + " A child you released and a child you did not release leave by the same status write. " + record.EndChildRule

const otherProjectChild = "A child of another project is not yours to release or end: it runs as the top of a tree of its own, in its own project, " +
	"once it has the legion label, and its own architect or a person moves it."

const (
	signOffChildInWorkflow = "SIGNOFF_CHILD_IN_WORKFLOW"
	signOffRestingRoot     = "SIGNOFF_RESTING_ROOT_IN_WORKFLOW"
	signOffChildOpen       = "SIGNOFF_CHILD_OPEN"
)

type acceptanceHold struct {
	code  string
	names string
}

const (
	beneathHolding   = "these issues beneath it are still in the workflow"
	restingHolding   = "these roots that rest on its approval are still in the workflow"
	openChildHolding = "these Dispatch children of it are open"
)

func (h acceptanceHold) holding() string {
	return acceptanceHolds[h.code].holding + ": " + h.names
}

const (
	restingAfter      = "The design-gate step of each rests on an approval of %[1]s, so %[1]s"
	restingTreeMover  = "Each is a tree of its own: its own architect, or a person, moves it."
	ownTreeChildMover = "A child that runs as a tree of its own is moved by its own architect or a person."
)

type architectAct string

const (
	actCloseRoot architectAct = "close_root"
	actStopTask  architectAct = "stop_task"
)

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
	return refused(h.code, fmt.Sprintf(text, key, h.names)), true
}

func (e *Engine) acceptanceHeld(ctx context.Context, tx pgx.Tx, issue record.Issue) (acceptanceHold, error) {
	members, err := e.treeMembers(ctx, tx, issue)
	if err != nil {
		return acceptanceHold{}, err
	}
	return e.acceptanceHeldOver(ctx, tx, issue, members)
}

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
	if signOffAccepts(s, pr) {
		if err := e.store.DropSetBacksOver(ctx, tx, s.issue.Key, PhaseStatus(phase.Retro)); err != nil {
			return intake.Result{}, err
		}
	}
	// The core's sign_off event writes the acceptance's sign-off (the adapter's Save, through
	// MarkSignedOff, keeping a generation's first moment), which the move into merging this sign-off
	// owes takes (followsSignOff), wherever it comes: the next move, one past later steps, or a held
	// parent's release. The core moves the task on with its sign-off pass, on every plan.
	refusal, err = e.coreEvents.SignOff(ctx, tx, s.issue.Key, "sign_off:"+s.issue.Key, fact.Task)
	return intake.Result{Refusal: refusal}, err
}

// signOffScope is the workflow core's judgement of the owner's sign-off of task, "" where the call
// names none, on issue as the record holds it in tx (CoreEvents.JudgeSignOff, read and never
// written), and where nothing refuses it the scope of the task the sign-off accepts. Each refusal
// of a task whose step waits for the join of its needs (SIGNOFF_JOIN_WAITING) writes one log line
// naming the issue and the task once its transaction commits, the route's read-only judgement or
// the fact's, so the refused calls can be counted.
func (e *Engine) signOffScope(ctx context.Context, tx pgx.Tx, issue record.Issue, task string) (TaskScope, *intake.Refusal, error) {
	refusal, judged, err := e.coreEvents.JudgeSignOff(ctx, tx, issue.Key, task)
	if err != nil {
		return TaskScope{}, nil, err
	}
	if refusal != nil {
		if refusal.Code == "SIGNOFF_JOIN_WAITING" {
			e.logOnCommit(ctx, "workflow: refused a sign-off of a task that waits for the join of its needs",
				"issue", issue.Key, "tree", issue.Tree, "task", judged, "code", "SIGNOFF_JOIN_WAITING")
		}
		return TaskScope{}, refusal, nil
	}
	s, err := e.scopeOf(ctx, tx, issue, judged)
	return s, nil, err
}

// acceptedReport is the report the owner's acceptance on w, the walk of issue's run, accepts, and
// whether a step stands before the acceptance (acceptedRoleOn): the phases row of the accepted
// step's role, or, where the acceptance is the task's first step, a row of no role stamped with the
// issue alone. StopForChildren names that report in the hold of a task that waits in accepting for
// its children, and says which of the two it is. A line that holds no acceptance is an error, never
// a first step: the caller's task stands at accepting, so such a line is a broken record.
func (e *Engine) acceptedReport(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk) (record.PhaseRow, bool, error) {
	place, ok := w.PlaceOf(phase.Accepting)
	if !ok {
		return record.PhaseRow{}, false, fmt.Errorf("accept %s: task %s of its line %v has no acceptance", issue.Key, w.Task, w.Line)
	}
	accepted, ok := acceptedRoleOn(w, place)
	if !ok {
		return record.PhaseRow{Issue: issue.Key}, false, nil
	}
	report, err := e.phaseRowOn(ctx, tx, issue, w, accepted)
	return report, true, err
}

func acceptedRoleOn(w Walk, place record.TaskPlace) (claim.Role, bool) {
	if place.Position < 2 {
		return "", false
	}
	return claim.Role(w.Steps[place.Position-2].Role), true
}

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

func signOffAccepts(s TaskScope, pr *record.PullRequest) bool {
	at := s.at()
	row, ok := s.walk.row(at, TriggerSignOff, record.TaskPlace{}, transitionSnapshot(at, pr))
	return ok && PhaseStatus(row.To) == PhaseStatus(phase.Retro)
}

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
