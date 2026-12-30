package api

import (
	"context"
	"time"

	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func projectIssueSummaries(ctx context.Context, q core.Queryer, now time.Time, issues []displaymodel.IssueSummary) error {
	if !core.ViewerHidesRows(ctx) {
		return nil
	}
	sees := core.ProjectSeen(ctx)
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
	}
	return core.HideListedClaimHolders(ctx, q, now, issues)
}

func (s *server) hideIssueHolders(ctx context.Context, claim **model.IssueClaim, liveness *model.IssueClaimLiveness, children []model.IssueChild) error {
	held := make([]core.HeldClaim, 0, 1+len(children))
	held = append(held, core.HeldClaim{Claim: claim, Liveness: liveness})
	for index := range children {
		held = append(held, core.HeldClaim{Claim: &children[index].Claim})
	}
	return core.HideClaimHolders(ctx, s.Deps.Store.Pool, time.Now(), held...)
}
