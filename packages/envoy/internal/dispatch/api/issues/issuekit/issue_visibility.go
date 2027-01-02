package issuekit

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func visibleIssueKeyColumn(key, viewerParam string) string {
	return "case when not " + access.IssueKeyHiddenClause(key, viewerParam) + " then " + key + " end"
}

func ProjectWrittenIssue(ctx context.Context, q store.Queryer, issue *model.Issue) {
	var projection core.IssueKeyProjection
	projection.Issue(issue)
	_ = projection.Apply(ctx, q, true)
	core.WithholdPriorities(ctx, &issue.Advances, &issue.AdvancesRevision)
	core.WithholdHiddenAdvances(ctx, q, issue)
}
