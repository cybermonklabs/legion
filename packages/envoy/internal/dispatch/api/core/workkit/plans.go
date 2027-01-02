package workkit

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/eventkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/sightkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type AdmittedPlanBodyKey struct{}

// RedactVisiblePlanReferences takes out of tasks, each a reader's copy, every reference to an issue that the request's
// viewer cannot see, and says whether it took anything out.
func RedactVisiblePlanReferences(ctx context.Context, q store.Queryer, tasks []*workflowstore.PlanTask) (bool, error) {
	return workflowstore.FilterHiddenReferences(tasks, nil, seenIssuesFor(ctx, q))
}

func seenIssuesFor(ctx context.Context, q store.Queryer) func([]string) (func(string) bool, error) {
	return func(issues []string) (func(string) bool, error) {
		seen, err := sightkit.SeenIssues(ctx, q, issues)
		return func(issue string) bool { return seen[issue] }, err
	}
}

// ProjectKeptPlan is a kept answer that is a plan, less the references to an issue that the request's viewer cannot
// see, and less each dependency input whose evidence such an issue recorded, as the task workflow's read leaves them
// out.
func ProjectKeptPlan(ctx context.Context, q store.Queryer, body []byte) ([]byte, error) {
	plan, err := eventkit.DecodeStoredPlan(body)
	if err != nil {
		return nil, fmt.Errorf("decode a kept plan: %w", err)
	}
	tasks := plan.References()
	owners, err := workflowstore.DependencyEvidenceIssues(ctx, q, tasks)
	if err != nil {
		return nil, err
	}
	if changed, err := workflowstore.FilterHiddenReferences(tasks, owners, seenIssuesFor(ctx, q)); err != nil || !changed {
		return body, err
	}
	return plan.Projected()
}

func PlanRecord(plan workflowstore.Plan) model.PlanRecord {
	record := model.PlanRecord{
		ID: plan.ID, Issue: plan.Issue, Generation: plan.Generation, Source: plan.Source, PlanGroup: plan.Group,
		TextEditBaseVersion: plan.TextEditBaseVersion,
		Tasks:               make([]model.PlanTask, len(plan.Tasks)),
	}
	if plan.Document != nil {
		document := *plan.Document
		record.ArtifactID, record.Version = &document.ArtifactID, &document.Version
	}
	for index, task := range plan.Tasks {
		record.Tasks[index] = model.PlanTask{
			ID: task.ID, BlockID: task.BlockID, Steps: task.Steps, Needs: task.Needs, Attesters: task.Attesters,
			Role: task.Role, Type: task.Type, Agent: task.Agent, Model: task.Model, Attests: task.Attests,
			Workspace: task.Workspace, Merges: task.Merges, Repository: task.Repository, PullRequest: task.PullRequest,
			ChildIssue: task.ChildIssue, QualifiedNeeds: task.QualifiedNeeds, DependencyInputs: task.DependencyInputs,
			FixesDefect: task.FixesDefect, Text: task.Text, Guidance: task.Guidance, RolePrompt: task.RolePrompt,
		}
	}
	return record
}
