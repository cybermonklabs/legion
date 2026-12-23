package api

import (
	"context"
	"log/slog"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

// Project the response, not the issue used to build a stored event or recovery point.
func projectWrittenIssue(ctx context.Context, q store.Queryer, issue *model.Issue) {
	projectIssueKeyFields(ctx, q, &issue.Parent, &issue.PriorityFrom)
}

func projectIssueKeyFields(ctx context.Context, q store.Queryer, fields ...**string) {
	if !viewerHidesRows(ctx) {
		return
	}
	var keys []string
	for _, field := range fields {
		if *field != nil {
			keys = append(keys, **field)
		}
	}
	if len(keys) == 0 {
		return
	}
	hidden, err := hiddenIssueKeys(ctx, q, keys)
	if err != nil {
		// The write can already have committed. Report its outcome without disclosing
		// addresses whose access could not be checked.
		slog.WarnContext(ctx, "dispatch: omit unverified issue relationships from a write reply", "route", routeName(ctx), "error", err)
	}
	for _, field := range fields {
		if *field != nil && (err != nil || hidden[**field]) {
			*field = nil
		}
	}
}
