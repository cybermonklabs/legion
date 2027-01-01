package legionkit

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// PlanFactsOf answers the plan facts of each of issues, in their order. It first takes from every plan of issues, Plan
// as well as Plans, each reference to an issue that the request's viewer does not see.
func PlanFactsOf(ctx context.Context, q store.Queryer, issues []workflowstore.IssuePlan) ([]model.PlanFacts, error) {
	var tasks []*workflowstore.PlanTask
	for _, issue := range issues {
		if issue.Plan != nil {
			for i := range issue.Plan.Tasks {
				tasks = append(tasks, &issue.Plan.Tasks[i])
			}
		}
		for _, selection := range issue.Plans {
			for i := range selection.Tasks {
				tasks = append(tasks, &selection.Tasks[i])
			}
		}
	}
	if _, err := core.RedactVisiblePlanReferences(ctx, q, tasks); err != nil {
		return nil, err
	}
	facts := make([]model.PlanFacts, len(issues))
	for index, issue := range issues {
		held := model.PlanFacts{
			Plans:     make([]model.PlanRecord, len(issue.Plans)),
			Ratings:   make([]model.PlanRating, len(issue.Ratings)),
			StartedAt: issue.StartedAt, EndedAt: issue.EndedAt,
			Attempts: issue.Attempts, Failures: issue.Failures,
			SetModelSteps: model.SetModelSteps(issue.SetModelSteps),
			Fixes:         issue.Fixes,
		}
		for place, selection := range issue.Plans {
			held.Plans[place] = core.PlanRecord(selection)
		}
		if issue.Experiment != nil {
			drawn := *issue.Experiment
			held.Experiment, held.Variant = &drawn.Experiment, &drawn.Variant
		}
		for place, rating := range issue.Ratings {
			held.Ratings[place] = model.PlanRating(rating)
		}
		facts[index] = held
	}
	return facts, nil
}
