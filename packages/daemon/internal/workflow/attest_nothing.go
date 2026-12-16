package workflow

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// attestsNothing says whether trigger, at at, is the fail of a step of s's task that attests the
// tasks its task needs and whose run attests none of them, its report naming no step
// (Walk.returnsUnnamed): a step of the type testing or review that is not the owner's acceptance
// (record.AttestingStep), of a task with no step of the type implementation that needs another
// task, for which the run's rules give no input (record.StoredPlan.AttestedInputs), as a run of
// the rules before task attestation gives none. Such a fail has no work of its own task to return,
// and no input to return either (returnAttested).
func attestsNothing(s TaskScope, at phase.Phase, trigger TriggerKind, target record.TaskPlace) bool {
	w := s.walk
	if s.plan == nil || !w.returnsUnnamed(at, trigger, target) {
		return false
	}
	place, placed := w.placeIn(at)
	step, found := record.StepAt(w.Steps, place)
	task, held := s.plan.TaskOf(w.Task)
	return placed && found && held && len(task.Needs) > 0 && !s.plan.Implements(w.Task) && record.AttestingStep(step) &&
		len(s.plan.AttestedInputs(w.Task, place.Position)) == 0
}

// failAttestingNothing records the fail of s's step that attests nothing (attestsNothing) as a
// defect of the issue, through the store write of a role's report_defect (defectReport), which the
// issue's next change carries (R22 of the amendment,
// dispatch://INFRA-3570/comment/cc4ed4c8-6817-4d74-9144-2e779edfc585), and moves the task on as
// the step's pass would (passTrigger), as a report that fails only tasks that are done counts as a
// pass of its step. So the step's record ends passed, and the defect carries what failed. A pass
// holds no review decision, so the move takes none of the failed review's.
func (e *Engine) failAttestingNothing(ctx context.Context, tx pgx.Tx, s TaskScope, trigger TriggerKind, handoff record.PhaseRow, pr *record.PullRequest,
	reason string,
) error {
	w := s.walk
	place, _ := w.placeIn(s.at())
	role := w.Steps[place.Position-1].Role
	failed := endOfTransition(w, trigger, s.placedAt(), stepSite{}, handoff)
	// A defect names the head its reporter saw (the defects table's own check): the commit the
	// failed step's end names, and the head of the task's pull request where its report names none.
	head := failed.Commit
	if head == "" && pr != nil {
		head = pr.HeadSHA
	}
	text := fmt.Sprintf("step %d (%s) of task %s failed, and its run attests none of the tasks the task needs, so no work goes back: %s",
		place.Position, role, w.Task, reason)
	id, err := e.store.PutDefect(ctx, tx, record.Defect{Issue: s.issue.Key, Generation: s.issue.Generation, Kind: record.DefectKindDefect,
		Text: text, Role: claim.Role(role), Head: head, ReportedAt: e.now()})
	if err != nil {
		return err
	}
	if err := e.waitNamesDefects(ctx, tx, s.issue, nil); err != nil {
		return err
	}
	if s, err = e.scopeAgain(ctx, tx, s); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a failed step that attests no task recorded a defect of the change and counts as passed",
		"issue", s.issue.Key, "task", w.Task, "step", place.Position, "defect", id)
	passed := handoff
	passed.Decision = nil
	return e.transition(ctx, tx, s, passTrigger(w), record.TaskPlace{}, passed, pr, reason)
}
