package lists

import (
	"context"

	apiissues "github.com/cybermonklabs/legion/dispatch/internal/api/issues"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/workflowstore"
)

func issuesFirstStepRecords(ctx context.Context, q store.Queryer, keys []string, limit int, visibleProjects []string) (map[string]apiissues.FirstStepRecords, error) {
	plans, err := workflowstore.IssuesPlans(ctx, q, keys)
	if err != nil {
		return nil, err
	}
	return apiissues.FirstStepRecordsOf(ctx, q, keys, plans, limit, visibleProjects)
}
