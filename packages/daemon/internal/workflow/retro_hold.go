package workflow

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// startTerminalChildWait enters the place saved by a terminal wait. The task is already at
// that place. There is no run to retry, so startMove opens the ordinary first entry or takes
// a merge GitHub already made.
func (e *Engine) startTerminalChildWait(ctx context.Context, tx pgx.Tx, s TaskScope, wait record.ChildrenWait) error {
	parent, w := s.issue, s.walk
	into := wait.Start
	steps := w.steps()
	if place, found := w.PlaceOf(into); into != w.afterSteps() || !found || len(steps) == 0 || w.Place != place {
		return fmt.Errorf("start the saved %s of %s: task %s stands at %+v of the line %v", into, parent.Key, w.Task, w.Place, w.Line)
	}
	rows, err := e.store.Phases(ctx, tx, parent.Key)
	if err != nil {
		return err
	}
	last, _ := record.StepRowOf(rows, claim.Role(w.Steps[len(steps)-1].Role), w.Task, len(steps))
	var reports []record.PhaseRow
	first := plan.JoinStart(len(steps), func(at int) bool { return w.Steps[at-1].Together })
	if first < len(steps) {
		reports = make([]record.PhaseRow, len(steps)-first+1)
		for place := first; place < len(steps); place++ {
			reports[place-first], _ = record.StepRowOf(rows, claim.Role(w.Steps[place-1].Role), w.Task, place)
		}
		reports[len(reports)-1] = last
	}
	pull, err := e.savedPull(ctx, tx, s, wait.TaskPull)
	if err != nil {
		return err
	}
	// A wait the hold migration left (20261222065143_obsolete_holds) keeps no pull request
	// selection, so savedPull answers the preceding release's lookup as legacy. Legacy work keeps an
	// earlier renderer's text, which named the pull request in its report (startTaskOf); this task
	// is composed now, from a report that names none, so the row read here is this start's decision.
	if pull.legacy {
		pull = decidedPull(pull.row)
	}
	s.issue.SetChildrenWait(nil)
	status := PhaseStatus(into)
	if err := e.status(ctx, tx, parent, status, ""); err != nil {
		return err
	}
	s.issue.Status = status
	if err := e.readRunning(ctx, tx, &s); err != nil {
		return err
	}
	if _, err := e.putScope(ctx, tx, &s); err != nil {
		return err
	}
	if binding := s.issue.LiveSlotBinding(); binding != nil && binding.Task == w.Task && e.cfg.SlotRule.KeepsSlotAt(s.issue, into) {
		if err := e.oweSlot(ctx, tx, &s.issue, *binding); err != nil {
			return err
		}
	}
	if err := e.store.MarkIssueMoved(ctx, tx, parent.Key, e.now()); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: the default task's child input is ready", "issue", parent.Key, "tree", parent.Tree,
		"task", w.Task, "act", "children_done", "from", phase.AwaitingChildren, "to", into, "status", s.issue.Status)
	return e.startMove(ctx, tx, s, pull.row, moveStart{into: into, role: w.endingRole(into), pull: pull,
		start:             record.WaitedStart{StartReport: moveReport(s.issue, last, reports, priorReportsOf(w)), StepWaitFrom: phase.AwaitingChildren, Readmission: wait.Readmission},
		skipsMergeForward: !w.RetroBesideMerge})
}
