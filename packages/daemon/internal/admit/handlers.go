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
	return []intake.Handler{admissionFirst{}, reopenMirror{blockers.NewMirror(records, project)}, reopenEngine{engine}, admission,
		workflow.WaitReconciler{Engine: engine}, workflow.GoalReconciler{Engine: engine}}
}

// ReopenDecision is filled before custody runs and read by the handlers of that same issue fact.
type ReopenDecision struct {
	Issue    string
	Join     *workflow.BoundReopen
	Deferred bool
}

type reopenDecisionKey struct{}

// WithReopenDecision shares the placement decision with the subsequent handlers of the fact.
func WithReopenDecision(ctx context.Context, decision *ReopenDecision) context.Context {
	return context.WithValue(ctx, reopenDecisionKey{}, decision)
}

func reopenDecisionOf(ctx context.Context, fact intake.Fact) *ReopenDecision {
	issue, ok := fact.(intake.DispatchIssue)
	decision, _ := ctx.Value(reopenDecisionKey{}).(*ReopenDecision)
	if ok && decision != nil && decision.Issue == issue.Key && (decision.Deferred || decision.Join != nil) {
		return decision
	}
	return nil
}

type reopenMirror struct{ *blockers.Mirror }

func (h reopenMirror) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	if decision := reopenDecisionOf(ctx, fact); decision != nil && decision.Deferred {
		return intake.Result{}, nil
	}
	return h.Mirror.Apply(ctx, tx, fact)
}

type reopenEngine struct{ *workflow.Engine }

var _ intake.Reader = reopenEngine{}
var _ intake.Settler = reopenEngine{}

func (h reopenEngine) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	if reopenDecisionOf(ctx, fact) != nil {
		return intake.Result{}, nil
	}
	return h.Engine.Apply(ctx, tx, fact)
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
