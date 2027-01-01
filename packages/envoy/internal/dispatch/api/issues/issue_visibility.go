package issues

import (
	"context"
	"errors"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

func projectIssueSummaries(ctx context.Context, issues []displaymodel.IssueSummary) {
	if !core.ViewerHidesRows(ctx) {
		return
	}
	sees := core.IssueKeySeen(ctx)
	issueSummaryKeys(issues).Withhold(func(key string) bool { return !sees(key) })
}

func issueSummaryKeys(issues []displaymodel.IssueSummary) core.IssueKeyProjection {
	projection := core.IssueKeyProjection{Fields: make([]**string, 0, 2*len(issues)), Lists: make([]*[]string, 0, 2*len(issues))}
	for i := range issues {
		issue := &issues[i]
		projection.Fields = append(projection.Fields, &issue.Parent, &issue.PriorityFrom)
		projection.Lists = append(projection.Lists, &issue.BlockedBy, &issue.Needs)
	}
	return projection
}

func otherIssueText(ctx context.Context, refused error) string {
	var other *workflowstore.OtherIssueError
	if errors.As(refused, &other) && !core.IssueKeySeen(ctx)(other.Issue) {
		return other.Naming("another issue")
	}
	return refused.Error()
}
