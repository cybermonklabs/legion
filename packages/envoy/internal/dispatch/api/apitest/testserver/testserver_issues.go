//go:build testhooks

package testserver

import (
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
)

func issuesTestInput(options apitest.IssuesTestOptions) issues.IssuesDepsInput {
	return issues.IssuesDepsInput{
		NewIssueLabel:       options.NewIssueLabel,
		NewIssueSession:     options.NewIssueSession,
		IssueCreateScope:    options.IssueCreateScope,
		OutageIssueProjects: options.OutageIssueProjects,
		ParentStatusRule:    *core.NewParentStatusRuleForTest(core.ParentStatusRuleFieldsForTest{Projects: slices.Sorted(slices.Values(options.ParentStatusRuleProjects))}),
	}
}

func issuesTestServed(options apitest.IssuesTestOptions, served *api.ServerForTest) {
	(*api.ServerDuplicateBoundForTest(served)) = options.DuplicateBound
	api.ServerDepsForTest(served).AdviceBound = options.AdviceBound
}

// TimelineBudget gives the optional reads of each issue timeline that served answers from now on
// the budget that the test chose (core.Deps.IssueTimelineBudget); zero gives back the production
// second. Set it only between requests.
func TimelineBudget(served *api.ServerForTest, budget time.Duration) {
	api.ServerDepsForTest(served).IssueTimelineBudget = budget
}

func issuesTestIssueMapLimit(options apitest.IssuesTestOptions, served *api.ServerForTest) {
	if options.IssueMapWalkLimit > 0 {
		(*api.ServerIssueMapWalkLimitForTest(served)) = options.IssueMapWalkLimit
	}
}

func issuesTestClaimWalk(options apitest.IssuesTestOptions, served *api.ServerForTest) {
	(*api.ServerClaimWalkStatementForTest(served)) = options.ClaimWalkStatement
	(*api.ServerClaimWalkBoundForTest(served)) = options.ClaimWalkBound
}

func issuesTestIssueLoad(options apitest.IssuesTestOptions, served *api.ServerForTest) {
	(*api.ServerAfterIssueLoadForTest(served)) = options.AfterIssueLoad
}
