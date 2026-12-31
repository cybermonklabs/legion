package issues

import (
	"context"

	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func projectIssueSummaries(ctx context.Context, issues []displaymodel.IssueSummary) {
	if !core.ViewerHidesRows(ctx) {
		return
	}
	sees := core.ProjectSeen(ctx)
	hidden := func(key string) bool {
		project, _, _ := strings.Cut(key, "-")
		return !sees(project)
	}
	for i := range issues {
		issue := &issues[i]
		if issue.Parent != nil && hidden(*issue.Parent) {
			issue.Parent = nil
		}
		if issue.PriorityFrom != nil && hidden(*issue.PriorityFrom) {
			issue.PriorityFrom = nil
		}
	}
}

func projectIssueKeyFields(ctx context.Context, q store.Queryer, fields ...**string) {
	issuekit.ProjectIssueKeys(ctx, q, nil, fields...)
}
