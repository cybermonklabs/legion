package lists

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

func projectIssueSummaries(ctx context.Context, issues []displaymodel.IssueSummary) {
	if !core.ViewerHidesRows(ctx) {
		return
	}
	sees := core.IssueKeySeen(ctx)
	issueSummaryKeys(issues).Withhold(func(key string) bool { return !sees(key) })
	for index := range issues {
		core.WithholdPriorities(ctx, &issues[index].Advances, &issues[index].AdvancesRevision)
	}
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
