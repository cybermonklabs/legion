package admit

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// Handlers answers the handlers of a fact in their order. The first takes the lock of admission for a fact that asks for
// admission later. A pass of admission holds that lock alone while it writes issues, Dispatch's copy of them and what a
// person decided. A fact that wrote such a row before it asked for the lock could wait for the pass while the pass waits
// for that row.
func Handlers(records record.Store, project string, engine *workflow.Engine, admission *Admission) []intake.Handler {
	return []intake.Handler{admissionFirst{}, blockers.NewMirror(records, project), engine, admission,
		workflow.WaitReconciler{Engine: engine}, workflow.GoalReconciler{Engine: engine}}
}

type admissionFirst struct{}

func (admissionFirst) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	if !asksAdmission(fact) {
		return intake.Result{}, nil
	}
	return intake.Result{}, store.LockAdmission(ctx, tx)
}

func asksAdmission(fact intake.Fact) bool {
	switch fact.(type) {
	case intake.DispatchIssue, intake.ForeignIssue, intake.Handover, intake.ChildAdoption, intake.DispatchConsumerPosition,
		intake.OwedPass, intake.ControllerTick, intake.SignalDeadline, intake.P0BoundChanged, intake.TreeLeave:
		return true
	}
	return passFact(fact)
}

func movesOrder(fact intake.Fact) (string, bool) {
	switch fact := fact.(type) {
	case intake.DispatchIssue:
		return fact.Key, !fact.Observed || fact.Delivered != nil
	case intake.StopReached:
		return fact.Issue, true
	case intake.TreeLeave:
		return fact.Issue.Key, true
	}
	return "", false
}
