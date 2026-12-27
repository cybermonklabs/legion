package api

import (
	"context"
	"log/slog"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func visibleIssueKeyColumn(key, viewerParam string) string {
	return "case when not " + issueKeyHiddenSQL(key, viewerParam) + " then " + key + " end"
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
		keys = append(keys, issue.UnmetBlockers...)
	}
	if len(keys) == 0 {
		return nil
	}
	hidden, err := hiddenIssueKeys(ctx, q, keys)
	if err != nil || len(hidden) == 0 {
		return err
	}
	hides := func(key string) bool { return hidden[key] }
	for i := range issues {
		issue := &issues[i]
		if issue.Parent != nil && hidden[*issue.Parent] {
			issue.Parent = nil
		}
		if issue.PriorityFrom != nil && hidden[*issue.PriorityFrom] {
			issue.PriorityFrom = nil
		}
		issue.UnmetBlockers = withoutHiddenKeys(issue.UnmetBlockers, hides)
	}
	return nil
}

func projectReadIssue(ctx context.Context, q store.Queryer, issue *model.Issue) error {
	if !viewerHidesRows(ctx) || len(issue.UnmetBlockers) == 0 {
		return nil
	}
	hidden, err := hiddenIssueKeys(ctx, q, slices.Clone(issue.UnmetBlockers))
	if err != nil {
		return err
	}
	issue.UnmetBlockers = withoutHiddenKeys(issue.UnmetBlockers, func(key string) bool { return hidden[key] })
	return nil
}

func projectWrittenIssue(ctx context.Context, q store.Queryer, issue *model.Issue) {
	projectIssueKeys(ctx, q, []**string{&issue.Parent, &issue.PriorityFrom}, &issue.UnmetBlockers)
}

func projectIssueKeys(ctx context.Context, q store.Queryer, fields []**string, lists ...*[]string) {
	if !viewerHidesRows(ctx) {
		return
	}
	var keys []string
	for _, field := range fields {
		if *field != nil {
			keys = append(keys, **field)
		}
	}
	for _, list := range lists {
		keys = append(keys, *list...)
	}
	if len(keys) == 0 {
		return
	}
	hidden, err := hiddenIssueKeys(ctx, q, keys)
	if err != nil {
		slog.WarnContext(ctx, "dispatch: omit unverified issue relationships from a write reply", "route", routeName(ctx), "error", err)
	}
	hides := func(key string) bool { return err != nil || hidden[key] }
	for _, field := range fields {
		if *field != nil && hides(**field) {
			*field = nil
		}
	}
	for _, list := range lists {
		*list = withoutHiddenKeys(*list, hides)
	}
}

func withoutHiddenKeys(keys []string, hides func(string) bool) []string {
	if !slices.ContainsFunc(keys, hides) {
		return keys
	}
	return slices.DeleteFunc(slices.Clone(keys), hides)
}
