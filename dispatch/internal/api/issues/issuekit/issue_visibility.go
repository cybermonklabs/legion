package issuekit

import (
	"context"

	"github.com/cybermonklabs/legion/dispatch/internal/access"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

func visibleIssueKeyColumn(key, viewerParam string) string {
	return "case when not " + access.IssueKeyHiddenClause(key, viewerParam) + " then " + key + " end"
}

func ProjectWrittenIssue(ctx context.Context, q store.Queryer, issue *model.Issue) {
	var projection core.IssueKeyProjection
	projection.Issue(issue)
	_ = projection.Apply(ctx, q, true)
	core.WithholdPriorities(ctx, &issue.Advances, &issue.AdvancesRevision)
}
