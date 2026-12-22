package workflowcore

import (
	"context"

	"github.com/jackc/pgx/v5"

	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// ScriptedRunner is the production composed runner over c (Runner) but for its step: a workflow
// event of the loaded issue is answered by script, in place of the workflow core, and script's
// effects are routed to the obligation table as the owner's composed step routes the core's own
// (core/daemon routing.coreEffect): an Open, Close or Moot goes to the table (composed.StepTable),
// whose effects follow in order, and every other effect stays a workflow effect of the issue. Any
// other event takes the production step. Owed identities are bound from that output as in
// production (bindOwedIdentities), so a scripted owe is carried only once its Open opened its
// obligation.
func ScriptedRunner(pool corerun.Pool, c Core, script func(workflow.State, workflow.Event) (workflow.State, []workflow.Effect),
) *corerun.Runner[composed.WorkflowState, composed.WorkflowEvent, composed.WorkflowEffect] {
	adapter := composedCore{Core: c, step: func(s composed.WorkflowState, e composed.WorkflowEvent) (composed.WorkflowState, []composed.WorkflowEffect) {
		if e.Part != composed.PartWorkflow || len(s.Issues) != 1 || s.Issues[0].Issue != e.Issue {
			return stepWorkflow(s, e)
		}
		at := e.Workflow.At
		issue, effects := script(s.Issues[0], e.Workflow)
		s.Issues = []workflow.State{issue}
		var out []composed.WorkflowEffect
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
				out = append(out, composed.WorkflowEffect{Part: composed.PartWorkflow, Issue: issue.Issue, Workflow: f})
				continue
			}
			table, answered := composed.StepTable(composed.DefaultLimits(), s.Table, given)
			s.Table = table
			for _, t := range answered {
				out = append(out, composed.WorkflowEffect{Part: composed.PartTable, Table: t})
			}
		}
		return s, out
	}}
	return corerun.NewComposed[composed.WorkflowState, composed.WorkflowEvent, composed.WorkflowEffect](pool, adapter)
}

// ComposedCore is the adapter Runner drives. A control of TestRunnerKeepsObligations embeds it and
// changes one method, so its runner is the production one but for that change.
type ComposedCore = composedCore

// Composed is the adapter Runner drives over c.
func Composed(c Core) ComposedCore { return composedCore{Core: c, step: stepWorkflow} }

// SettleSubject is the task whose pull request a Settle loads as the state's (settleSubject).
var SettleSubject = settleSubject

// PullRequestOf is pr as c's loader gives it to the core (pullRequestOf).
func (c Core) PullRequestOf(issue record.Issue, pr record.PullRequest) workflow.PullRequest {
	return c.pullRequestOf(issue, pr)
}

// StartReportOf is the report row and the phase the carrier's start of f, an owe_task or an
// await_agent of subject, carries to the engine, as the carrier composes that start (owedStart on
// the owed task's line, owedOn), read in tx through c's store: the row a start entering its place
// hands Engine.EnterStep, and the row and the phase a start where the task stands hands
// Engine.StartStep.
func (c Core) StartReportOf(ctx context.Context, tx pgx.Tx, subject string, f workflow.Effect) (record.PhaseRow, phase.Phase, error) {
	on, err := c.owedOn(ctx, tx, subject, f.Owe.Task, f.Owe.Place)
	if err != nil {
		return record.PhaseRow{}, "", err
	}
	s, err := c.owedStart(ctx, tx, subject, f, on, owedIdentity{}, false, false)
	return s.handoff, s.from, err
}
