package workflowcore

import (
	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// ScriptedRunner is the production composed runner over c (Runner) but for its step: a workflow
// event of the loaded issue is answered by script, in place of the workflow core, and script's
// effects are routed to the obligation table as the owner's composed step routes the core's own
// (core/daemon routing.coreEffect): an Open, Close or Moot goes to the table (composed.StepTable),
// whose effects follow in order, and every other effect stays a workflow effect of the issue. Any
// other event takes the production step. Owed identities are bound from that output as in
// production (bindOwedIdentities), so a scripted owe is carried only once its Open opened its
// obligation.
func ScriptedRunner(pool store.TxPool, c Core, script func(workflow.State, workflow.Event) (workflow.State, []workflow.Effect),
) *corerun.Runner[composed.WorkflowDeliveryState, composed.WorkflowDeliveryEvent, composed.WorkflowDeliveryEffect] {
	adapter := composedCore{Core: c, step: func(s composed.WorkflowDeliveryState, e composed.WorkflowDeliveryEvent) (composed.WorkflowDeliveryState, []composed.WorkflowDeliveryEffect) {
		if e.Part != composed.PartWorkflow || len(s.Workflow.Issues) != 1 || s.Workflow.Issues[0].Issue != e.Workflow.Issue {
			return stepWorkflowDelivery(s, e)
		}
		at := e.Workflow.Workflow.At
		issue, effects := script(s.Workflow.Issues[0], e.Workflow.Workflow)
		s.Workflow.Issues = []workflow.State{issue}
		var out []composed.WorkflowDeliveryEffect
		for _, f := range effects {
			var given composed.TableEvent
			switch f.Kind {
			case workflow.EffectOpen:
				given = composed.OpenEvent(at, f.Open)
			case workflow.EffectClose:
				given = composed.CloseEvent(at, f.Close)
			case workflow.EffectMoot:
				given = composed.MootEvent(at, f.Moot)
			default:
				out = append(out, composed.WorkflowDeliveryEffect{Part: composed.PartWorkflow,
					Workflow: composed.WorkflowEffect{Part: composed.PartWorkflow, Issue: issue.Issue, Workflow: f}})
				continue
			}
			table, answered := composed.StepTable(composed.DefaultLimits(), s.Workflow.Table, given)
			s.Workflow.Table = table
			for _, t := range answered {
				out = append(out, composed.WorkflowDeliveryEffect{Part: composed.PartTable,
					Workflow: composed.WorkflowEffect{Part: composed.PartTable, Table: t}})
			}
		}
		return s, out
	}}
	return corerun.NewComposed[composed.WorkflowDeliveryState, composed.WorkflowDeliveryEvent, composed.WorkflowDeliveryEffect](pool, adapter, adapter)
}
