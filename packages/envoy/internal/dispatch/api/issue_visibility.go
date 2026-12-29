package api

import (
	"context"
	"log/slog"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func visibleIssueKeyColumn(key, viewerParam string) string {
	return "case when not " + access.IssueKeyHiddenClause(key, viewerParam) + " then " + key + " end"
}

func projectIssueSummaries(ctx context.Context, issues []displaymodel.IssueSummary) {
	if !viewerHidesRows(ctx) {
		return
	}
	sees := projectSeen(ctx)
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

func projectWrittenIssue(ctx context.Context, q store.Queryer, issue *model.Issue) {
	projectIssueKeys(ctx, q, []*[]string{&issue.UnmetBlockers}, &issue.Parent, &issue.PriorityFrom)
}

func projectIssueKeyFields(ctx context.Context, q store.Queryer, fields ...**string) {
	projectIssueKeys(ctx, q, nil, fields...)
}

// projectIssueKeys is hideUnseenIssueKeys for a write's reply, which the write has already
// committed: where the read of what the viewer sees fails, it drops every key of the lists and
// clears every field.
func projectIssueKeys(ctx context.Context, q store.Queryer, lists []*[]string, fields ...**string) {
	err := hideUnseenIssueKeys(ctx, q, lists, fields...)
	if err == nil {
		return
	}
	slog.WarnContext(ctx, "dispatch: omit unverified issue relationships from a write reply", "route", routeName(ctx), "error", err)
	for _, list := range lists {
		if *list != nil {
			*list = []string{}
		}
	}
	for _, field := range fields {
		*field = nil
	}
}

// hideUnseenIssueKeys drops from each list, and clears in each field, every issue key the
// request's viewer does not see. A list it drops a key from is a new slice, in the same order.
func hideUnseenIssueKeys(ctx context.Context, q store.Queryer, lists []*[]string, fields ...**string) error {
	if !viewerHidesRows(ctx) {
		return nil
	}
	var keys []string
	for _, list := range lists {
		keys = append(keys, *list...)
	}
	for _, field := range fields {
		if *field != nil {
			keys = append(keys, **field)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	hidden, err := hiddenIssueKeys(ctx, q, keys)
	if err != nil {
		return err
	}
	isHidden := func(key string) bool { return hidden[key] }
	for _, list := range lists {
		if slices.ContainsFunc(*list, isHidden) {
			*list = slices.DeleteFunc(slices.Clone(*list), isHidden)
		}
	}
	for _, field := range fields {
		if *field != nil && hidden[**field] {
			*field = nil
		}
	}
	return nil
}
