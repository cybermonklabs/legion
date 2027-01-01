package checks

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/projects/{key}/spec-check-results", Caller: routing.Caller{Kind: routing.CallerResultsToken}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Record one result of one check of the spec files, written by the CI job that ran it {commit, check, " +
			"verdict, observed}: only a results token, which the secrets broker mints for one GitHub Actions run, writes it " +
			"(403 RESULTS_SCOPE_REQUIRED for every other credential). A commit that is no commit id, a blank check or a " +
			"verdict that is none of pass, fail and could_not_run is 400 RESULT_INPUT, and a member the body does not " +
			"declare is ignored, except role in any case, which is 400 RESULT_INPUT, logged as each refusal of a body that names role. A results token writes the results of the project it names alone: any other project's path " +
			"is 403 PROJECT_SCOPE, whether or not that project exists, and a person who may not see the project is answered " +
			"404 PROJECT_NOT_FOUND. " +
			specResultProofText + " 502 GITHUB_UNREADABLE when GitHub does not answer the read of the spec files or the " +
			"workflow file: the result was not judged, and the job writes it again. " +
			specResultKeptText,
		Handler:     (&Server{Server: s}).recordSpecCheckResultV2,
		GoingExempt: "only a CI job's results token writes it, and the going loop acts as an agent session",
		Resource:    "spec-check-results", Kind: routing.KindCollection, Key: "{id}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: specCheckResultInput{}},
		Shape: core.RouteShape{Status: http.StatusCreated, Response: model.SpecCheckResult{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathProject, ProjectScopedCallers: true,
		ResultsScope: true,
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.ProjectMissingRefusal, core.GitHubReadFailedRefusal,
			{Condition: apicode.ResultInputInvalid, Code: apicode.ResultInput},
			{Condition: apicode.ProjectNotCovered, Code: apicode.ProjectScope},
			{Condition: apicode.CredentialNotAResultsToken, Code: apicode.ResultsScopeRequired},
			{Condition: apicode.ResultCommitNotTheRuns, Code: apicode.CommitNotTheRuns},
			{Condition: apicode.RunRepositoryNotTheProjects, Code: apicode.RepositoryNotTheProjects},
			{Condition: apicode.CheckRunOfAnotherCommit, Code: apicode.CheckRunNotTheRuns},
			{Condition: apicode.CheckRunUnrecorded, Code: apicode.CheckRunUnreadable},
			{Condition: apicode.SpecFilesProblematic, Code: apicode.SpecFilesRefused},
			{Condition: apicode.CheckNotInSpecFiles, Code: apicode.CheckNotInFiles},
			{Condition: apicode.CheckRunNotTheChecksJob, Code: apicode.CheckNotThisJobs},
			{Condition: apicode.WorkflowFileUnshown, Code: apicode.WorkflowNotShown},
		},
		RefusalForm: routing.RefusalProblem,
	}
})
