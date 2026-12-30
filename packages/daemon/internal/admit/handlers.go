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
// for that row. The first handler also takes the lock for a fact that writes the whole row of an issue that a pass can admit,
// start or resume, or of a queued root for which a pass records what a listing shows. Without it, that write could put back
// the row that the fact read before the pass. An event of a document takes the lock only where a gate names the document as
// its own or as its basis. The event of a gate's own document can write such an issue, and an event of either document
// changes the gates that it listed, which would leave out a gate that a pass copies to a re-admitted root meanwhile. No gate
// can come to name the document after the handler's read: other facts wait for the project barrier, and a pass makes a gate
// only as a copy of one that names the same documents.
func Handlers(records record.Store, project string, engine *workflow.Engine, admission *Admission) []intake.Handler {
	return []intake.Handler{admissionFirst{records}, blockers.NewMirror(records, project), engine, admission,
		workflow.WaitReconciler{Engine: engine}, workflow.GoalReconciler{Engine: engine}}
}

type admissionFirst struct{ records record.Store }

func (a admissionFirst) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	asks, err := a.asks(ctx, tx, fact)
	if err != nil || !asks {
		return intake.Result{}, err
	}
	return intake.Result{}, store.LockAdmission(ctx, tx)
}

func (a admissionFirst) asks(ctx context.Context, tx pgx.Tx, fact intake.Fact) (bool, error) {
	document, ok := fact.(intake.DispatchArtifact)
	if !ok {
		return asksAdmission(fact), nil
	}
	own, err := a.records.GatesForArtifact(ctx, tx, document.ArtifactID)
	if err != nil || len(own) > 0 {
		return true, err
	}
	resting, err := a.records.GatesForBasisArtifact(ctx, tx, document.ArtifactID)
	return len(resting) > 0, err
}

func asksAdmission(fact intake.Fact) bool {
	switch fact.(type) {
	case intake.DispatchIssue, intake.ForeignIssue, intake.Handover, intake.ChildAdoption, intake.DispatchConsumerPosition,
		intake.OwedPass, intake.ControllerTick, intake.SignalDeadline, intake.P0BoundChanged,
		intake.StopReached, intake.GateRegistered, intake.TaskStopped, intake.BackwardMove, intake.SignOff, intake.RestartPhase:
		return true
	}
	return passFact(fact)
}
