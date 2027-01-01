//go:build testhooks

package testserver

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/cireportwire"
)

// TestReportRow mounts the handler of a CI run's test report in a test's server alone, at the address
// that INFRA-7182 decided. Dispatch declares no route for it in its own table: the route is declared
// on Huma after #21792 and #21389 land (INFRA-4843), and the publisher job cannot send a report until
// then. The row holds the rules that the handler's tests rely on: the results token's caller rule,
// the project of the path, the strict body and the refusals.
func TestReportRow(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/projects/{key}/test-reports", Caller: core.CallerRule{Kind: core.CallerResultsTokenForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:    core.SightPathForAPI,
		Resource: "test-reports", Kind: core.KindCollectionForAPI,
		Description: "Record the test report of one GitHub Actions run attempt, in a test's server alone.",
		Handler:     api.TestReportHandlerForTest(s),
		Body:        core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: cireportwire.TestReportInput{}},
		Shape:       core.RouteShape{Status: http.StatusCreated, Response: cireportwire.TestReportReceipt{}},
		Scope:       core.ScopeProjectForAPI, ProjectOf: core.ProjectPathProjectForAPI, ProjectScopedCallers: true,
		ResultsScope: true,
		NoCommand:    "The publisher job of a CI run sends this operation with its results token.",
		GoingExempt:  "only a CI job's results token writes it, and the going loop acts as an agent session",
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.ProjectMissingRefusal, core.ProjectNotCoveredRefusal,
			core.ValueInvalidRefusal,
			{Condition: apicode.TestReportNeedsResultsToken, Code: apicode.ResultsScopeRequired},
			{Condition: apicode.TestReportListIncomplete, Code: apicode.ReportDeclarationsIncomplete},
			{Condition: apicode.TestReportRunNotTheTokens, Code: apicode.ReportNotTheRuns},
			{Condition: apicode.TestReportCommitNotTheTokens, Code: apicode.CommitNotTheRuns},
			{Condition: apicode.TestReportRepositoryElsewhere, Code: apicode.RepositoryNotTheProjects},
			{Condition: apicode.TestReportSourceNotAllowed, Code: apicode.ReportSourceRefused},
			{Condition: apicode.TestReportCheckRunUnrecorded, Code: apicode.CheckRunUnreadable},
			{Condition: apicode.TestReportCheckRunElsewhere, Code: apicode.CheckRunNotTheRuns},
			{Condition: apicode.TestReportUnbound, Code: apicode.ReportNotBound},
		},
		RefusalForm: core.RefusalProblem,
	}
}

// RegisterWithTestReports mounts package api's table and TestReportRow.
func RegisterWithTestReports(mux api.RouteMux, lifetime context.Context, deps core.Deps) *api.ServerForTest {
	return api.RegisterWithForTest(mux, lifetime, deps, RegistriesWithRows(TestReportRow))
}
