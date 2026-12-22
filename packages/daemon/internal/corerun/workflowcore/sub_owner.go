package workflowcore

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func setTaskOwnership(issue record.Issue, stored *record.StoredPlan, bindings map[string]record.SubWorkflow, l line, task *workflow.Task) error {
	if !l.planned {
		return nil
	}
	binding, bound := bindings[task.ID]
	if bound && !binding.View {
		task.Bound = workflow.BoundPart{Task: task.ID, Child: binding.Child, ReportRevision: binding.ReportRevision}
		task.BoundHeads = inputsOf(binding.ReportedHeads)
		task.BoundReady = record.TaskWorkReady(stored, task.ID, bindings)
		if len(l.steps) == 0 {
			return nil
		}
	}
	if l.task.Owner == "" && l.task.PartOf == "" {
		return nil
	}
	owner, err := record.TaskOwnerClaim(issue.Project, issue, stored, task.ID)
	if err != nil {
		return err
	}
	task.OwnerClaim = string(owner)
	if len(l.steps) != 0 && l.steps[0].Role == workflow.SubOwner {
		task.OwnersRetro = true
	}
	return nil
}

// PartsForTask reads the same task and binding records as the fact's loader, without applying or
// settling anything. The route can compare these immutable heads before writing the handoff.
func PartsForTask(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, stored *record.StoredPlan, task string) (workflow.PartsRead, *intake.Refusal, error) {
	bindings, err := record.TaskBindings(ctx, tx, records, stored)
	if err != nil {
		return workflow.PartsRead{}, nil, err
	}
	c := Core{store: records}
	lines := linesOf(stored)
	tasks := make([]workflow.Task, 0, len(lines))
	for _, l := range lines {
		part, err := c.task(ctx, tx, issue, l)
		if err != nil {
			return workflow.PartsRead{}, nil, err
		}
		if err := setTaskOwnership(issue, stored, bindings, l, &part); err != nil {
			return workflow.PartsRead{}, nil, err
		}
		tasks = append(tasks, part)
	}
	read, refusal := workflow.PartsForTask(tasks, task)
	if refusal != nil {
		return workflow.PartsRead{}, refusalOf(*refusal), nil
	}
	return read, nil, nil
}
