package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/projects/{key}/test-reports", Auth: authAny, Versions: onlyV2,
		Resource: "test-reports", Kind: kindCollection,
		Sight:       sightPath,
		Description: "Record the Bazel test outcomes of one GitHub Actions run attempt. Dispatch verifies the repository, job, run, attempt and checkout before storing the report. The receipt identifies the stored report and lists refused and stale bindings. Only the CI job's results token may write a report.",
		Handler:     s.postTestReport,
		Body:        requestBody{Kind: bodyJSON, Type: testReportInput{}},
		Shape:       routeShape{Status: http.StatusCreated, Response: testReportReceipt{}},
		Scope:       scopeProject, ProjectOf: projectPathProject, ResultsScope: true, ProjectScopedCallers: true,
		NoCommand: "The CI publisher writes this operation using its job's results token.",
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal,
			{Condition: apicode.ResultInputInvalid, Code: apicode.ResultInput},
			{Condition: apicode.TestReportNeedsResultsToken, Code: apicode.ResultsScopeRequired},
			{Condition: apicode.TestReportCommitMismatch, Code: apicode.CommitNotTheRuns},
			{Condition: apicode.TestReportRepositoryMismatch, Code: apicode.RepositoryNotTheProjects},
			{Condition: apicode.TestReportRepositoryUnconfirmed, Code: apicode.DefaultRepositoryIDsNotRecorded},
			{Condition: apicode.TestReportRunMismatch, Code: apicode.CheckRunNotTheRuns},
			{Condition: apicode.TestReportJobMismatch, Code: apicode.CheckNotThisJobs},
			{Condition: apicode.TestReportGitHubUnreadable, Code: apicode.CheckRunUnreadable},
			{Condition: apicode.TestReportGitHubNotShown, Code: apicode.CheckRunNotShown},
		},
	}
})
