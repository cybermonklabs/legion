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
	beneathAccepted       = "A parent is accepted only once no issue beneath it is still in the workflow and not in verifying"
	restingAfter          = "The design-gate step of each rests on an approval of %[1]s, so %[1]s"
	restingTreeMover      = "Each is a tree of its own: its own architect, or a person, moves it."
	restingAcceptedAfter  = restingAfter + " is accepted after them. " + restingTreeMover
	childrenAcceptedAfter = "A parent is accepted after its children, a child that runs as a tree of its own included: run each one to done, releasing one that was never released. " + otherProjectChild
	ownTreeChildMover     = "A child that runs as a tree of its own is moved by its own architect or a person."
)

type architectAct string

const (
	actSignOff   architectAct = "sign_off"
	actCloseRoot architectAct = "close_root"
	actStopTask  architectAct = "stop_task"
)

type holdTexts struct {
	holding    string
	refusals   map[architectAct]string
	retro      string
	childRules bool
}

func (h acceptanceHold) refusal(act architectAct, key, back string) (intake.Result, bool) {
	if h.code == "" {
		return intake.Result{}, false
	}
	text, ok := acceptanceHolds[h.code].refusals[act]
	if !ok {
		return refused(h.code, fmt.Sprintf("%s is held by %s, which names %s, so this %s changed nothing", key, h.code, h.names, act)), true
	}
	return refused(h.code, fmt.Sprintf(text, key, h.names, back)), true
}

func heldAcceptanceBack(w Walk) string {
	if back := record.ReturnStep(w.steps(), phase.Accepting); back != phase.Accepting {
		return ", a held acceptance as " + string(back)
	}
	return ""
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
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return intake.Result{}, err
	}
	s, refusal, err := e.signOffRefusal(ctx, tx, *issue, stored, fact.Task)
	if err != nil || refusal != nil {
		return intake.Result{Refusal: refusal}, err
	}
	view, w := s.issue, s.walk
	issue = &view
	place, report, _, err := e.acceptedReport(ctx, tx, *issue, w)
	if err != nil {
		return intake.Result{}, err
	}
	pr, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil {
		return intake.Result{}, err
	}
	if signOffAccepts(s, pr) {
		if err := e.store.DropSetBacksOver(ctx, tx, issue.Key, PhaseStatus(phase.Retro)); err != nil {
			return intake.Result{}, err
		}
	}
	if err := e.store.MarkSignedOff(ctx, tx, s.taskID, place, e.now()); err != nil {
		return intake.Result{}, err
	}
	return intake.Result{}, e.transition(ctx, tx, s, TriggerSignOff, record.TaskPlace{}, report, pr, "")
}

func (e *Engine) acceptedReport(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk) (record.TaskPlace, record.PhaseRow, bool, error) {
	place, ok := w.PlaceOf(phase.Accepting)
	if !ok {
		return record.TaskPlace{}, record.PhaseRow{}, false, fmt.Errorf("accept %s: task %s of its line %v has no acceptance", issue.Key, w.Task, w.Line)
	}
	accepted, ok := acceptedRoleOn(w, place)
	if !ok {
		return place, record.PhaseRow{Issue: issue.Key}, false, nil
	}
	report, err := e.phaseRowOn(ctx, tx, issue, w, accepted)
	return place, report, true, err
}

func acceptedRoleOn(w Walk, place record.TaskPlace) (claim.Role, bool) {
	if place.Position < 2 {
		return "", false
	}
	return claim.Role(w.Steps[place.Position-2].Role), true
}

// SignOffRefusal is the refusal the architect's sign_off fact meets as the daemon records its
// issue now, nil where the sign-off is taken: the fences every architect's request meets
// (requestRefusal: the tree's architect, the generation and the run of accepting the route read),
// then the hold of an issue for its plan's unrecorded needs (sinksHeldCallOn, on the plan it reads
// once for the hold and the act's scope alike), as the fact meets them in the same order
// (Engine.apply), then every hold of signOff, read and never written, so the sign_off route judges
// a sign-off in a read-only transaction before it writes anything in Dispatch, and the fact judges
// it again in its own. It reads the task the fact names,
// or the one task at accepting (signOffRefusal), and judges the sign-off on that task's scope,
// walk and pull-request row (scopePullRequestRow), as signOff moves it. accepts says whether the
// sign-off accepts the issue (signOffAccepts): only such a sign-off writes retro in Dispatch ahead
// of its fact, and one its plan moves to a later step writes nothing ahead, since its
// transition's status row writes that step's status. An issue the daemon does not record is
// refused nothing and answers accepts, for the fact's handler to decide.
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
	s, refusal, err := e.signOffRefusal(ctx, tx, *issue, stored, fact.Task)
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
