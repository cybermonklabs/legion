package api

import (
	"context"
	"log/slog"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func visibleIssueKeyColumn(key, viewerParam string) string {
	return "case when exists (select 1 from issues source where source.key = " + key + ") and not " + issueKeyHiddenSQL(key, viewerParam) + " then " + key + " end"
}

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

func projectWrittenIssue(ctx context.Context, q store.Queryer, issue *model.Issue) {
	projectIssueKeyFields(ctx, q, &issue.Parent, &issue.PriorityFrom)
	for _, field := range []*[]string{&issue.BlockedBy, &issue.Needs} {
		seen, err := seenIssueKeys(ctx, q, *field)
		if err != nil {
			slog.WarnContext(ctx, "dispatch: omit unverified issue dependencies from a write reply", "route", routeName(ctx), "error", err)
			seen = []string{}
		}
		*field = seen
	}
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
		slog.WarnContext(ctx, "dispatch: omit unverified issue relationships from a write reply", "route", routeName(ctx), "error", err)
	}
	for _, field := range fields {
		if *field != nil && (err != nil || hidden[**field]) {
			*field = nil
		}
	}
}
