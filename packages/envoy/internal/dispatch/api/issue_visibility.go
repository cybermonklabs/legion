package api

import (
	"context"
	"log/slog"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func visibleIssueKeyColumn(key, viewerParam string) string {
	return "case when not " + access.IssueKeyHiddenClause(key, viewerParam) + " then " + key + " end"
}

func projectIssueSummaries(ctx context.Context, issues []displaymodel.IssueSummary) {
	if !viewerHidesRows(ctx) {
		return
	}
	sees := projectSeen(ctx)
	hidden := func(key *string) bool {
		if key == nil {
			return false
		}
		project, _, _ := strings.Cut(*key, "-")
		return !sees(project)
	}
	for i := range issues {
		issue := &issues[i]
		if hidden(issue.Parent) {
			issue.Parent = nil
		}
		if hidden(issue.PriorityFrom) {
			issue.PriorityFrom = nil
		}
	}
}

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
		slog.WarnContext(ctx, "dispatch: omit unverified issue relationships from a write reply", "route", routeName(ctx), "error", err)
	}
	for _, field := range fields {
		if *field != nil && (err != nil || hidden[**field]) {
			*field = nil
		}
	}
}
