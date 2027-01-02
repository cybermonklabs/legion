package checks

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/projects/{key}/results",
	Caller:      routing.Caller{Kind: routing.CallerResultsToken},
	Sight:       routing.SightPath,
	OwnerRules:  []store.OwnerRule{store.OwnerReadsCommitRecords},
	Description: "Record one spec-file check result from the CI job that ran it {commit, check, verdict, observed}. The broker's results token names the run, attempt, repository and check-run ID (403 RESULTS_SCOPE_REQUIRED for other credentials, 403 COMMIT_NOT_THE_RUNS for another commit and 403 REPOSITORY_NOT_THE_PROJECTS for another project repository). Unexpected body members are 400 RESULT_INPUT, and Dispatch logs each refusal of a body that names role. Dispatch takes the name and commit from its stored CI check run in either CI serving mode. For new check runs, the webhook listeners need ENVOY_GITHUB_CI_COPIES=on and Dispatch's CI intake must be running. The write returns 503 CHECK_RUN_UNREADABLE until the check run is stored. A recorded check run at another commit is 403 CHECK_RUN_NOT_THE_RUNS. Dispatch reads .dispatch/spec at the tested commit and the workflow file at the token's job_workflow_sha. The files must validate (409 SPEC_FILES_REFUSED), contain the check (409 CHECK_NOT_IN_FILES) and show that the check run belongs to the named job or specific matrix leg (409 CHECK_NOT_THIS_JOBS). A missing workflow file is 409 WORKFLOW_NOT_SHOWN. A temporary file read failure is 503 FILES_UNREADABLE or WORKFLOW_UNREADABLE. Dispatch keeps at most 2000 characters of observed. Answers 201 with a new stored row {id, seq, kind, attestation}, an in-toto statement whose recorder is the run's session and principal. The results GET also serves historical rows written by Dispatch's former CI-results reader.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).RecordSpecCheckResult(arg0, arg1)
	},
	GoingExempt: "only a CI job's results token writes it, and the going loop acts as an agent session",

	WriteClass:   routing.ScopeProject,
	Successor:    core.SuccessorIs(http.MethodPost, "/projects/{key}/spec-check-results"),
	ResultsScope: true,
	Shape: core.RouteShape{
		Status: http.StatusCreated, Response: model.SpecCheckResult{}, Request: specCheckResultInput{},
	},
})
