package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/cireportwire"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/results", Caller: core.CallerRule{Kind: core.CallerResultsTokenForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:    core.SightFilteredForAPI,
		Resource: "results", Kind: core.KindCollectionForAPI,
		Description: "Record a result of the kind that kind names. The one kind this operation takes yet is test_report; a body that names no kind, or another kind, is 400 RESULT_INPUT naming kind. " +
			"project names the project the result is of: a body that names none is 400 RESULT_INPUT naming project, a project that the token may not write is 403 PROJECT_SCOPE, and a project that does not exist, or a private one that the token's person does not see, is 404 PROJECT_NOT_FOUND. " +
			"A test_report is the test report of one GitHub Actions run attempt: the tested commit, the complete declaration list of the tested tree, and one outcome for each declaring test. It has no dry run: a body that names dry_run is 400 RESULT_INPUT naming it, and a dry_run query parameter, which this operation does not declare, is 400 QUERY_KEY_UNKNOWN. " +
			"Only the publisher job's results token may send it (403 RESULTS_SCOPE_REQUIRED). Dispatch reads the report's identity from the token's GitHub claims alone and reads nothing from GitHub: " +
			"a repository, run, attempt or event that the body names and the token does not is 403 REPORT_NOT_THE_RUNS, another commit is 403 COMMIT_NOT_THE_RUNS, and a repository that is not the project's default one is 403 REPOSITORY_NOT_THE_PROJECTS. " +
			"The repository's settings (DISPATCH_REPOSITORY_SETTINGS) must name its GitHub ID, its publisher at the default branch and the calling workflow as a producer, and the run must be a pull request's merge ref, a push to the default branch, a merge bot staging push the bot recorded, or a merge group the settings allow; any other run is 403 REPORT_SOURCE_REFUSED. " +
			"A pull request's report is bound to the merge commit's second parent, which must be the commit of the token's check run in Dispatch's CI record (503 CHECK_RUN_UNREADABLE until it is recorded, 403 CHECK_RUN_NOT_THE_RUNS for another commit) and a head of the pull request; a head that Dispatch has not recorded, or a merge group commit that it has not recorded from a merge_group event for the run's ref, is 503 REPORT_NOT_BOUND. " +
			"A body whose JSON does not fit the schema's types, such as a file list that is not a list of objects, is 400 INVALID_JSON; a report with no declaration list, one that is not complete, or one that names a test, issue or check longer than 1,024 bytes is 400 REPORT_DECLARATIONS_INCOMPLETE. Every refusal stores nothing. " +
			"A report binds only checks of the project the token names. The receipt names the stored report and lists each declared check it refused, among them each declared at a revision above the check's, and each it took at a revision older than the check's. The same report sent again answers its first receipt, whatever the order of its members and the case of its project.",
		Handler: (&server{Server: s}).postResult,
		Body:    core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: resultInput{}},
		Shape: core.RouteShape{
			Status: http.StatusCreated, Response: cireportwire.TestReportReceipt{},
			Refusals: []core.RouteAnswer{
				{Status: http.StatusBadRequest, Body: core.ErrorBody{}},
				{Status: http.StatusForbidden, Body: core.ErrorBody{}},
				{Status: http.StatusNotFound, Body: core.ErrorBody{}},
				{Status: http.StatusServiceUnavailable, Body: core.ErrorBody{}},
			},
		},
		Scope:        core.ScopeProjectInBodyForAPI,
		ResultsScope: true,
		NoCommand:    "The publisher job of a CI run sends this operation with its results token.",
		GoingExempt:  "only a CI job's results token writes it, and the going loop acts as an agent session",
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.ProjectMissingRefusal, core.ProjectNotCoveredRefusal,
			{Condition: apicode.ResultKindNotTaken, Code: apicode.ResultInput},
			{Condition: apicode.ResultProjectUnnamed, Code: apicode.ResultInput},
			{Condition: apicode.ResultDryRunNotTaken, Code: apicode.ResultInput},
			{Condition: apicode.TestReportNeedsResultsToken, Code: apicode.ResultsScopeRequired},
			{Condition: apicode.TestReportInputInvalid, Code: apicode.ResultInput},
			{Condition: apicode.TestReportListIncomplete, Code: apicode.ReportDeclarationsIncomplete},
			{Condition: apicode.TestReportRunNotTheTokens, Code: apicode.ReportNotTheRuns},
			{Condition: apicode.TestReportCommitNotTheTokens, Code: apicode.CommitNotTheRuns},
			{Condition: apicode.TestReportRepositoryElsewhere, Code: apicode.RepositoryNotTheProjects},
			{Condition: apicode.TestReportSourceNotAllowed, Code: apicode.ReportSourceRefused},
			{Condition: apicode.TestReportCheckRunUnrecorded, Code: apicode.CheckRunUnreadable},
			{Condition: apicode.TestReportCheckRunElsewhere, Code: apicode.CheckRunNotTheRuns},
			{Condition: apicode.TestReportUnbound, Code: apicode.ReportNotBound},
		},
	}
})
