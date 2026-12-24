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

type ComposedCore = composedCore

func Composed(c Core) ComposedCore { return composedCore{Core: c, step: stepWorkflow} }

// LostWorkerKey and ParseLostWorkerKey are the writer and the one reader of a worker-loss mark.
var (
	LostWorkerKey      = lostWorkerKey
	ParseLostWorkerKey = parseLostWorkerKey
)

var SettleSubject = settleSubject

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
	s, err := c.owedStart(ctx, tx, subject, f, on, owedIdentity{}, false)
	return s.handoff, s.from, err
}
