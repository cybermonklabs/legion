package api

import (
	"context"

	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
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
		if slices.ContainsFunc(issue.UnmetBlockers, hidden) {
			issue.UnmetBlockers = slices.DeleteFunc(slices.Clone(issue.UnmetBlockers), hidden)
		}
	}
}
