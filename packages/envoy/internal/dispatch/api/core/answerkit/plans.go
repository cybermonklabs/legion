package answerkit

import (
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type PlanRecordInput struct {
	Actor *model.Actor `json:"actor"`
	report.PlanWrite
}

func planTaskDefinition(task report.PlanTaskInput) workflowstore.PlanTask {
	return workflowstore.PlanTask{
		ID: task.ID, BlockID: task.BlockID, Steps: task.Steps, Needs: task.Needs, Attesters: task.Attesters,
		Role: task.Role, Type: task.Type, Agent: task.Agent, Model: task.Model, Attests: task.Attests,
		Workspace: task.Workspace, Merges: task.Merges, Repository: task.Repository, PullRequest: task.PullRequest,
		ChildIssue: task.ChildIssue, FixesDefect: task.FixesDefect,
	}
}

func planTaskInputOf(task workflowstore.PlanTask) report.PlanTaskInput {
	return report.PlanTaskInput{
		ID: task.ID, BlockID: task.BlockID, Steps: task.Steps, Needs: task.Needs, Attesters: task.Attesters,
		Role: task.Role, Type: task.Type, Agent: task.Agent, Model: task.Model, Attests: task.Attests,
		Workspace: task.Workspace, Merges: task.Merges, Repository: task.Repository, PullRequest: task.PullRequest,
		ChildIssue: task.ChildIssue, FixesDefect: task.FixesDefect,
	}
}

func (input PlanRecordInput) StoreTasks() []workflowstore.PlanTask {
	if input.Tasks == nil {
		return nil
	}
	tasks := make([]workflowstore.PlanTask, len(input.Tasks))
	for i, task := range input.Tasks {
		tasks[i] = planTaskDefinition(task)
	}
	return tasks
}

func (input PlanRecordInput) HasDisposition() bool {
	return len(input.Cancellations) != 0 || len(input.Transfers) != 0
}

// PlanForm classifies a plan write the same way for the route's caller gate and for the handler.
// A text edit names previous_version. A task plan defines a task with a task-form field, or names
// only dispositions with an empty task list, or asks Dispatch to read the tasks from the document.
// Any other write is a positional plan.
func (input PlanRecordInput) PlanForm(tasks []workflowstore.PlanTask) (textEdit, taskForm bool) {
	switch {
	case input.PreviousVersion != nil:
		return true, false
	case input.TasksFromDocument:
		return false, true
	case len(tasks) == 0:
		return false, tasks != nil && input.HasDisposition()
	}
	return false, workflowstore.IsTaskPlan(tasks)
}

func (input PlanRecordInput) MatchesLegacyPlan(held workflowstore.Plan) bool {
	if input.Generation == nil || input.Source == nil {
		return false
	}
	var document workflowstore.PlanDocument
	if held.Document != nil {
		document = *held.Document
	}
	return input.Document() == document && apiform.ChangesNothing(input, PlanHeld(input, held), apiform.NoSetterRecorded, "")
}

func (input PlanRecordInput) Document() workflowstore.PlanDocument {
	var document workflowstore.PlanDocument
	if input.ArtifactID != nil {
		document.ArtifactID = *input.ArtifactID
	}
	if input.Version != nil {
		document.Version = *input.Version
	}
	return document
}
