package lists

import (
	"context"

	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func issuesFirstStepRecords(ctx context.Context, q store.Queryer, keys []string, limit int, visibleProjects []string) (map[string]apiissues.FirstStepRecords, error) {
	plans, err := workflowstore.IssuesPlans(ctx, q, keys)
	if err != nil {
		return nil, err
	}
	return apiissues.FirstStepRecordsOf(ctx, q, keys, plans, limit, visibleProjects)
}
