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

const childrenLeave = otherProjectChild + " A child you released and a child you did not release leave by the same status write. " + record.EndChildRule

const otherProjectChild = "A child of another project is not yours to release or end: it runs as the top of a tree of its own, in its own project, " +
	"once it has the legion label, and its own architect or a person moves it."

const (
	signOffChildInWorkflow = "SIGNOFF_CHILD_IN_WORKFLOW"
	signOffChildOpen       = "SIGNOFF_CHILD_OPEN"
)

type acceptanceHold struct {
	code  string
	names string
}

const (
	beneathHolding   = "these issues beneath it are still in the workflow"
	openChildHolding = "these Dispatch children of it are open"
)

const ownTreeChildMover = "A child that runs as a tree of its own is moved by its own architect or a person."

type architectAct string

const (
	actCloseRoot architectAct = "close_root"
	actStopTask  architectAct = "stop_task"
)

type holdTexts struct {
	close string
}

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

func (e *Engine) closeHeldOver(ctx context.Context, tx pgx.Tx, issue record.Issue, members []record.Issue) (acceptanceHold, error) {
	if open := record.WorkBeneath(issue, members); len(open) > 0 {
		return acceptanceHold{code: signOffChildInWorkflow, names: strings.Join(open, ", ")}, nil
	}
	children, err := e.childrenOpenForClose(ctx, tx, issue)
	if err != nil || len(children) == 0 {
		return acceptanceHold{}, err
	}
	return acceptanceHold{code: signOffChildOpen, names: openChildNames(children)}, nil
}

func (e *Engine) childrenOpenForClose(ctx context.Context, tx pgx.Tx, issue record.Issue) ([]record.OpenChild, error) {
	mirrored, err := e.store.DispatchChildren(ctx, tx, []string{issue.Key})
	if err != nil {
		return nil, err
	}
	rows := mirrored[issue.Key]
	if len(rows) == 0 {
		return nil, nil
	}
	keys := make([]string, len(rows))
	for at, row := range rows {
		keys[at] = row.Key
	}
	read, err := e.store.IssuesByKey(ctx, tx, keys)
	if err != nil {
		return nil, err
	}
	recorded := make(map[string]record.Issue, len(read))
	for _, child := range read {
		recorded[child.Key] = child
	}
	var open []record.OpenChild
	for _, row := range rows {
		var child *record.Issue
		if found, ok := recorded[row.Key]; ok {
			child = &found
		}
		if record.ChildOpenForClose(row, child) {
			open = append(open, record.OpenChild{Key: row.Key, Status: record.ChildShownStatus(row, child)})
		}
	}
	return open, nil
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
	refusal, err = e.coreEvents.SignOff(ctx, tx, s.issue.Key, "sign_off:"+s.issue.Key, fact.Task)
	return intake.Result{Refusal: refusal}, err
}

func (e *Engine) signOffScope(ctx context.Context, tx pgx.Tx, issue record.Issue, task string) (TaskScope, *intake.Refusal, error) {
	refusal, judged, err := e.coreEvents.JudgeSignOff(ctx, tx, issue.Key, task)
	if err != nil {
		return TaskScope{}, nil, err
	}
	if refusal != nil {
		if refusal.Code == "SIGNOFF_JOIN_WAITING" {
			e.logOnCommit(ctx, "workflow: refused a sign-off of a task whose first step has not started",
				"issue", issue.Key, "tree", issue.Tree, "task", judged, "code", "SIGNOFF_JOIN_WAITING")
		}
		return TaskScope{}, refusal, nil
	}
	s, err := e.scopeOf(ctx, tx, issue, judged)
	return s, nil, err
}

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
