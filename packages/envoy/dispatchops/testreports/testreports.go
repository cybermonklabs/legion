// Package testreports declares the operation by which the publisher job of a CI run gives Dispatch
// the test report of its run attempt. Package api of internal/dispatch holds the handler
// (TestReportOperations), and package cireport the statements.
package testreports

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/cireportwire"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("test-reports", routing.Policy{})

// Record takes one test report of the path's project.
var Record = routing.Declare(Operations, routing.Operation[RecordInput, RecordAnswer]{
	Huma: huma.Operation{
		Method:        http.MethodPost,
		Path:          "/projects/{key}/test-reports",
		DefaultStatus: http.StatusCreated,
		Description: "Record the test report of one GitHub Actions run attempt: the tested commit, the complete declaration list of the tested tree, and one outcome for each declaring test. " +
			"Only the publisher job's results token may send it (403 RESULTS_SCOPE_REQUIRED). A results token writes the reports of the project it names alone: any other project's path is 403 PROJECT_SCOPE, and a person who may not see the project is answered 404 PROJECT_NOT_FOUND. " +
			"A body that lacks a member the schema requires, such as the declaration list (inventory), its tree or its file list, or whose JSON does not fit the schema's types, is 400 INVALID_INPUT naming the member, and so is a member that the report does not declare, at any depth, or a repository, commit, run, attempt, run kind, event or parents that is malformed. A test report has no dry run: a body that names dry_run is 400 INVALID_INPUT, and a dry_run query parameter, which this operation does not declare, is 400 QUERY_KEY_UNKNOWN. " +
			"Dispatch reads the report's identity from the token's GitHub claims alone and reads nothing from GitHub: " +
			"a repository, run, attempt or event that the body names and the token does not is 403 REPORT_NOT_THE_RUNS, another commit is 403 COMMIT_NOT_THE_RUNS, and a repository that is not the project's default one is 403 REPOSITORY_NOT_THE_PROJECTS. " +
			"The repository's settings (DISPATCH_REPOSITORY_SETTINGS) must name its GitHub ID, its publisher at the default branch and the calling workflow as a producer, and the run must be a pull request's merge ref, a push to the default branch, a merge bot staging push the bot recorded, or a merge group the settings allow; any other run is 403 REPORT_SOURCE_REFUSED. " +
			"A pull request's report is bound to the merge commit's second parent, which must be the commit of the token's check run in Dispatch's CI record (503 CHECK_RUN_UNREADABLE until it is recorded, 403 CHECK_RUN_NOT_THE_RUNS for another commit) and a head of the pull request; a head that Dispatch has not recorded, or a merge group commit that it has not recorded from a merge_group event for the run's ref, is 503 REPORT_NOT_BOUND. " +
			"A declaration list that is not complete, whose counts, files or outcomes do not hold, or that names a test, issue or check longer than 1,024 bytes is 400 REPORT_DECLARATIONS_INCOMPLETE. Every refusal stores nothing, and Dispatch never reads a missing list as an empty one. " +
			"A report binds only checks of the project the token names. The receipt names the stored report and lists each declared check it refused, among them each declared at a revision above the check's, and each it took at a revision older than the check's. The same report sent again answers its first receipt, whatever the order of its members.",
	},
	Policy: routing.Policy{
		Caller:   routing.Caller{Kind: routing.CallerResultsToken},
		Versions: routing.OnlyV2,
		Sight:    routing.SightPath,
		Resource: "test-reports", Kind: routing.KindCollection,
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathProject, ProjectScopedCallers: true,
		ResultsScope: true,
		NoCommand:    "The publisher job of a CI run sends this operation with its results token.",
		Refusals: []apicode.Refusal{
			{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown},
			{Condition: apicode.ProjectMissing, Code: apicode.ProjectNotFound},
			{Condition: apicode.ProjectNotCovered, Code: apicode.ProjectScope},
			{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput},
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
	},
})

// RecordInput is a test report sent to the project of its path. Huma reads the body by its type; the
// handler holds the body's text to that type strictly, since a report's words are its evidence.
type RecordInput struct {
	routing.Chain
	Key  string `path:"key"`
	Body cireportwire.TestReportInput
}

// RecordAnswer is the receipt of the stored report.
type RecordAnswer struct{ Body cireportwire.TestReportReceipt }
