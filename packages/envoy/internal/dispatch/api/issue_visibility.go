package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func visibleIssueKeyColumn(key, viewerParam string) string {
	return "case when not " + issueKeyHiddenSQL(key, viewerParam) + " then " + key + " end"
}

// Project relationships after either listing has selected its page, without changing its order or total.
func projectIssueSummaries(ctx context.Context, q store.Queryer, issues []displaymodel.IssueSummary) error {
	if !viewerHidesRows(ctx) {
		return nil
	}
	var keys []string
	for i := range issues {
		issue := &issues[i]
		if issue.Parent != nil {
			keys = append(keys, *issue.Parent)
		}
		if issue.PriorityFrom != nil {
			keys = append(keys, *issue.PriorityFrom)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	hidden, err := hiddenIssueKeys(ctx, q, keys)
	if err != nil || len(hidden) == 0 {
		return err
	}
	for i := range issues {
		issue := &issues[i]
		if issue.Parent != nil && hidden[*issue.Parent] {
			issue.Parent = nil
		}
		if issue.PriorityFrom != nil && hidden[*issue.PriorityFrom] {
			issue.PriorityFrom = nil
		}
	}
	return nil
}
