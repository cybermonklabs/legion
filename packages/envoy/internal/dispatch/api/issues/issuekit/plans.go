package issuekit

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// RedactVisiblePlanVersions takes out of each version, in place, the references to an issue that the
// request's viewer cannot see.
func RedactVisiblePlanVersions(ctx context.Context, q store.Queryer, versions []workflowstore.MadePlan) error {
	var tasks []*workflowstore.PlanTask
	for i := range versions {
		for j := range versions[i].Plan.Tasks {
			tasks = append(tasks, &versions[i].Plan.Tasks[j])
		}
	}
	_, err := core.RedactVisiblePlanReferences(ctx, q, tasks)
	return err
}
