package issues

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

func projectIssueSummaries(ctx context.Context, issues []displaymodel.IssueSummary) {
	if !core.ViewerHidesRows(ctx) {
		return
	}
	for i := range issues {
		issues[i].Parent = core.ShownIssueKey(ctx, issues[i].Parent)
		issues[i].PriorityFrom = core.ShownIssueKey(ctx, issues[i].PriorityFrom)
	}
}
