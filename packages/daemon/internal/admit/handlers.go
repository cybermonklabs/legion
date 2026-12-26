package admit

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func Handlers(records record.Store, project string, engine *workflow.Engine, admission *Admission) []intake.Handler {
	return []intake.Handler{
		blockers.NewMirror(records, project),
		admissionWorkflow{engine, admission},
		admission,
		workflow.WaitReconciler{Engine: engine},
		workflow.GoalReconciler{Engine: engine},
	}
}

type admissionWorkflow struct {
	*workflow.Engine
	admission *Admission
}

func (h admissionWorkflow) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	var issue, id string
	switch f := fact.(type) {
	case intake.WaitNews:
		issue, id = f.Issue, f.ID
	case intake.WaitDue:
		issue, id = f.Issue, f.ID
	default:
		return h.Engine.Apply(ctx, tx, fact)
	}
	debt, ok := ctx.Value(factDebtKey{h.admission}).(*factDebt)
	if !ok {
		return h.Engine.Apply(ctx, tx, fact)
	}
	before, returning, err := h.admission.soleDeclaredWait(ctx, tx, issue, id)
	if err != nil {
		return intake.Result{}, err
	}
	result, err := h.Engine.Apply(ctx, tx, fact)
	if err != nil || !returning {
		return result, err
	}
	ended, found, err := h.admission.store.RunOfWait(ctx, tx, issue, id)
	if err == nil && found && ended.Ref == before && ended.Wait != nil && ended.Wait.EndedAt != nil {
		debt.declaredReturn = issue
	}
	return result, err
}

func (a *Admission) soleDeclaredWait(ctx context.Context, tx pgx.Tx, key, id string) (record.StepRef, bool, error) {
	issue, err := a.store.Issue(ctx, tx, key)
	if err != nil || issue == nil || issue.ReleasedForWaitAt == nil {
		return record.StepRef{}, false, err
	}
	read, err := a.readPass(ctx, tx)
	if err != nil {
		return record.StepRef{}, false, err
	}
	_, facts, _, _, err := blockers.JudgeLine(ctx, tx, a.store, a.project, read.issues, record.OwnSlots(read.issues, read.slots), read.facts, nil, a.now())
	if err != nil {
		return record.StepRef{}, false, err
	}
	waits := facts.Waits[key]
	runs := facts.DeclaredWaits[key]
	if waits.WaitingOn == "" || len(waits.Issues) != 0 || len(runs) != 1 {
		return record.StepRef{}, false, nil
	}
	run := runs[0]
	return run.Ref, run.Wait.ID == id && a.declaredWaitReleased(*issue, run), nil
}
