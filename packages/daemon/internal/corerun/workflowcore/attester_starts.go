package workflowcore

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type attesterPlace struct {
	task  string
	place int64
}

// prepareAttesterStarts resolves the session for the starts the first pure step
// proposed. If a claim changes, the core decides the start again with the actual
// agent and role, before any obligation or owner notice can name the old one.
func (c composedCore) prepareAttesterStarts(ctx context.Context, tx pgx.Tx, subject string,
	before, next composed.WorkflowState, event composed.WorkflowEvent, effects []composed.WorkflowEffect,
) (composed.WorkflowState, []composed.WorkflowEffect, error) {
	if len(before.Issues) != 1 || !before.Issues[0].Attests {
		return next, effects, nil
	}
	var issue record.Issue
	seen := map[attesterPlace]string{}
	for {
		changed := false
		for _, effect := range effects {
			if !attesterStart(effect) {
				continue
			}
			o := effect.Workflow.Owe
			key := attesterPlace{o.Task, o.Place}
			if _, tried := seen[key]; tried {
				continue
			}
			s := before.Issues[0]
			i := slices.IndexFunc(s.Tasks, func(t workflow.Task) bool { return t.ID == o.Task })
			if i < 0 || o.Place < 1 || o.Place > int64(len(s.Tasks[i].Line)) {
				continue
			}
			line := s.Tasks[i].Line[o.Place-1]
			if !attesterWork(line) {
				continue
			}
			seen[key] = ""
			if issue.Key == "" {
				var err error
				issue, err = c.issue(ctx, tx, subject)
				if err != nil {
					return next, nil, err
				}
			}
			t := s.Tasks[i]
			completing := implementationReport(s, t, o.Place, event)
			step, err := c.flow.PrepareIndependentAttester(ctx, tx, issue, o.Task,
				record.TaskPlace{Kind: record.PlaceStep, Position: int(o.Place)}, o.FromAgentWait, t.At != o.Place, completing)
			if err != nil {
				return next, nil, err
			}
			if step.IndependentAgent == "" {
				continue
			}
			line, err = projectLineStep(issue.Project, issue.Key, line.Phase, claim.Role(step.Role), step, true, true)
			if err != nil {
				return next, nil, err
			}
			s.Tasks = slices.Clone(s.Tasks)
			s.Tasks[i].Line = slices.Clone(s.Tasks[i].Line)
			s.Tasks[i].Line[o.Place-1] = line
			if len(s.AgentWaiters) != 0 {
				s.AgentWaiters = slices.Clone(s.AgentWaiters)
				for j := range s.AgentWaiters {
					w := &s.AgentWaiters[j]
					if w.Task == o.Task && w.Place == o.Place && w.Generation == s.Generation {
						w.Claim, w.Agent, w.ClaimAgent, w.Start.Claim = line.Claim, line.Agent, line.ClaimAgent, line.Claim
						w.Start.Role = line.Role
					}
				}
			}
			if event.Part == composed.PartWorkflow && event.Workflow.Kind == workflow.EventAwaitAgent &&
				event.Workflow.AgentStart.Task == o.Task && event.Workflow.AgentStart.Place == o.Place {
				event.Workflow.AgentStart.Claim, event.Workflow.AgentStart.Role = line.Claim, line.Role
			}
			before.Issues = []workflow.State{s}
			seen[key] = line.Claim
			changed = true
		}
		if !changed {
			break
		}
		next, effects = c.step(before, event)
	}
	for key, token := range seen {
		if token != "" && !slices.ContainsFunc(effects, func(effect composed.WorkflowEffect) bool {
			o := effect.Workflow.Owe
			return attesterStart(effect) && o.Task == key.task && o.Place == key.place && o.Claim == token
		}) {
			return next, nil, fmt.Errorf("task %s step %d of %s lost its independent start", key.task, key.place, subject)
		}
	}
	return next, effects, nil
}

// The report may have arrived before the pull request opened, in which case
// the event that moves the task on does not carry the implementation completion.
func implementationReport(s workflow.State, task workflow.Task, target int64, event composed.WorkflowEvent) record.OwnerImplementationReport {
	place := min(task.At, target-1)
	for place > 0 && !task.Line[place-1].Implements {
		place--
	}
	if place == 0 {
		return record.OwnerImplementationReport{}
	}
	if place == task.At && event.Part == composed.PartWorkflow && event.Workflow.Kind == workflow.EventReport {
		r := event.Workflow.Report
		if r.Task == task.ID || r.Task == "" && len(s.Tasks) == 1 {
			return record.OwnerImplementationReport{Task: task.ID, Claim: r.Claim, Session: r.Session, Head: r.Commit}
		}
	}
	for _, row := range s.Rows {
		if row.Task == task.ID && row.Place == place && row.Claim != "" && row.Commit != "" && row.Session != "" {
			return record.OwnerImplementationReport{Task: task.ID, Claim: row.Claim, Session: row.Session, Head: row.Commit}
		}
	}
	return record.OwnerImplementationReport{}
}

func attesterWork(step workflow.LineStep) bool {
	return (step.Attests || step.Owner) && step.Phase != workflow.Accepting &&
		(step.Type == string(plan.TypeTesting) || step.Type == string(plan.TypeReview))
}

func attesterStart(effect composed.WorkflowEffect) bool {
	return effect.Part == composed.PartWorkflow &&
		(effect.Workflow.Kind == workflow.EffectOweTask || effect.Workflow.Kind == workflow.EffectAwaitAgent)
}
