package workflowcore

import (
	"context"

	"github.com/jackc/pgx/v5"

	composed "github.com/cybermonklabs/legion/packages/daemon/internal/core/daemon"
	"github.com/cybermonklabs/legion/packages/daemon/internal/core/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/corerun"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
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

var (
	LostWorkerKey      = lostWorkerKey
	ParseLostWorkerKey = parseLostWorkerKey
)

var SettleSubject = settleSubject

func (c Core) PullRequestOf(issue record.Issue, pr record.PullRequest) workflow.PullRequest {
	return c.pullRequestOf(issue, pr)
}

func (c Core) StartReportOf(ctx context.Context, tx pgx.Tx, subject string, f workflow.Effect) (record.PhaseRow, phase.Phase, error) {
	on, err := c.owedOn(ctx, tx, subject, f.Owe.Task, f.Owe.Place)
	if err != nil {
		return record.PhaseRow{}, "", err
	}
	s, err := c.owedStart(ctx, tx, subject, f, on, owedIdentity{}, false)
	return s.handoff, s.from, err
}
