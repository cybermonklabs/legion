package core

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// ciEvidence is the reader of Dispatch's CI record (Deps.CIEvidence): the one deps holds, else the
// record in deps' database.
func (d Deps) CiEvidence() cievents.HeadsReader {
	if d.CIEvidence != nil || d.Store == nil {
		return d.CIEvidence
	}
	return cievents.StoreReader{Queryer: d.Store.Pool}
}

// WorkflowContext is ctx with the settings that a read of a task workflow applies: whether a carry
// the gate kept at a merge of the base lets the merger start (ForwardMergeManualResults,
// workflowstore.WithForwardMergeManualResults). Each path that reads a workflow to decide what may
// start reads it under this context, so they agree: every route (throughLayers), the check states
// settler (settleRound), the merge bot gate (GateReader) and the notice passes.
func (d Deps) WorkflowContext(ctx context.Context) context.Context {
	return workflowstore.WithForwardMergeManualResults(ctx, d.ForwardMergeManualResults)
}
