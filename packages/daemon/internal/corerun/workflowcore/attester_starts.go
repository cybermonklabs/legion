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
			var completing record.OwnerImplementationReport
			t := s.Tasks[i]
			if event.Part == composed.PartWorkflow && event.Workflow.Kind == workflow.EventReport &&
				t.At >= 1 && t.At < o.Place && t.Line[t.At-1].Owner && t.Line[t.At-1].Implements {
				r := event.Workflow.Report
				if r.Task == o.Task || r.Task == "" && len(s.Tasks) == 1 {
					completing = record.OwnerImplementationReport{Task: o.Task, Claim: r.Claim, Session: r.Session, Head: r.Commit}
				}
			}
			step, err := c.flow.PrepareIndependentAttester(ctx, tx, issue, o.Task,
				record.TaskPlace{Kind: record.PlaceStep, Position: int(o.Place)}, completing)
			if err != nil {
				return next, nil, err
			}
			if step.IndependentAgent == "" {
				continue
			}
			role := claim.Role(step.Role)
			token, err := record.StepRunClaim(issue.Project, issue.Key, role, step, true)
			if err != nil {
				return next, nil, err
			}
			line.Claim, line.Role, line.Owner, line.Attests = string(token), step.Role, false, true
			line.Agent, line.ClaimAgent = string(step.IndependentAgent), string(step.IndependentAgent)
			s.Tasks = slices.Clone(s.Tasks)
			s.Tasks[i].Line = slices.Clone(s.Tasks[i].Line)
			s.Tasks[i].Line[o.Place-1] = line
			if len(s.AgentWaiters) != 0 {
				s.AgentWaiters = slices.Clone(s.AgentWaiters)
				for j := range s.AgentWaiters {
					w := &s.AgentWaiters[j]
					if w.Task == o.Task && w.Place == o.Place && w.Generation == s.Generation {
						w.Claim, w.Agent, w.ClaimAgent, w.Start.Claim = line.Claim, line.Agent, line.ClaimAgent, line.Claim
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

func attesterWork(step workflow.LineStep) bool {
	return (step.Attests || step.Owner) && step.Phase != workflow.Accepting &&
		(step.Type == string(plan.TypeTesting) || step.Type == string(plan.TypeReview))
}

func attesterStart(effect composed.WorkflowEffect) bool {
	return effect.Part == composed.PartWorkflow &&
		(effect.Workflow.Kind == workflow.EffectOweTask || effect.Workflow.Kind == workflow.EffectAwaitAgent)
}
