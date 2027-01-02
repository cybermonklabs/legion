//go:build testhooks

package testserver

import (
	"cmp"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
)

func issueTestOptions(options TestServerOptions) apitest.IssuesTestOptions {
	issues := options.IssuesTestOptions
	issues.NewIssueLabel = cmp.Or(options.NewIssueLabel, issues.NewIssueLabel)
	issues.NewIssueSession = cmp.Or(options.NewIssueSession, issues.NewIssueSession)
	issues.DuplicateBound = cmp.Or(options.DuplicateBound, issues.DuplicateBound)
	issues.IssueMapWalkLimit = cmp.Or(options.IssueMapWalkLimit, issues.IssueMapWalkLimit)
	issues.ClaimWalkStatement = cmp.Or(options.ClaimWalkStatement, issues.ClaimWalkStatement)
	issues.ClaimWalkBound = cmp.Or(options.ClaimWalkBound, issues.ClaimWalkBound)
	issues.IssueCreateScope = options.IssueCreateScope || issues.IssueCreateScope
	if options.AfterIssueLoad != nil {
		issues.AfterIssueLoad = options.AfterIssueLoad
	}
	if options.OutageIssueProjects != nil {
		issues.OutageIssueProjects = options.OutageIssueProjects
	}
	if options.ParentStatusRuleProjects != nil {
		issues.ParentStatusRuleProjects = options.ParentStatusRuleProjects
	}
	return issues
}

func issuesTestInput(options apitest.IssuesTestOptions) issues.IssuesDepsInput {
	return issues.IssuesDepsInput{
		NewIssueLabel:        options.NewIssueLabel,
		NewIssueSession:      options.NewIssueSession,
		ControllerHolders:    options.ControllerHolders,
		ControllerFeedHolder: options.ControllerFeedHolder,
		IssueCreateScope:     options.IssueCreateScope,
		OutageIssueProjects:  options.OutageIssueProjects,
		ParentStatusRule:     *core.NewParentStatusRuleForTest(core.ParentStatusRuleFieldsForTest{Projects: slices.Sorted(slices.Values(options.ParentStatusRuleProjects))}),
	}
}

func issuesTestServed(options apitest.IssuesTestOptions, served *api.ServerForTest) {
	(*api.ServerDuplicateBoundForTest(served)) = options.DuplicateBound
	api.ServerDepsForTest(served).AdviceBound = options.AdviceBound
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
