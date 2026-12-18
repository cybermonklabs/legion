package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/projects/{key}/results",
	Caller:      callerRule{Kind: callerResultsToken, Refusal: apicode.ResultsScopeRequired},
	Sight:       sightPath,
	Description: "Record one result of one check of the spec files, written by the CI job that ran it {commit, check, verdict, observed}: only a results token, which the secrets broker mints for one GitHub Actions run, writes it (403 RESULTS_SCOPE_REQUIRED for every other credential), and any other body member is 400 RESULT_INPUT naming it. Dispatch reads the rest from the token, from GitHub and from .dispatch/spec at the run's commit: commit must be the run's (403 COMMIT_NOT_THE_RUNS), the run's repository must be the project's default repository, the two names compared without case (403 REPOSITORY_NOT_THE_PROJECTS), GitHub must name the run's check run at that commit (403 CHECK_RUN_NOT_THE_RUNS; 403 CHECK_RUN_NOT_SHOWN when GitHub answers 403 or 404 for it), the graph logic must take the files as spec-check does (409 SPEC_FILES_REFUSED naming the first problem), and the files must hold the check (409 CHECK_NOT_IN_FILES) with its job the check run's job, as the workflow file the run's job ran shows it, read at the commit of that file that ran (the token's job_workflow_sha), which for a run of a branch that calls the default branch's file is not the commit the run tested (409 CHECK_NOT_THIS_JOBS saying why not; 409 WORKFLOW_NOT_SHOWN when GitHub answers 403 or 404 for that file): a check run named exactly the check's job is that job's only where the file has one job of that name, with no matrix, and no matrix job whose leg can make the name; a name that is the job's name and a leg in parentheses is a leg of that job only where the file makes the job a matrix job, no job with no matrix has the name and no other matrix job's leg can make it; GitHub names the check run of a job of a called workflow `<calling job> / <job>`, so a name is read whole and after each \" / \", and is the job's only where one reading passes those two rules and no job of the file makes another reading; a job named by an expression leaves every name unproven. 503 CHECK_RUN_UNREADABLE, FILES_UNREADABLE or WORKFLOW_UNREADABLE when GitHub does not answer. A result keeps 2000 characters of observed: a longer text is its first 500 characters, a line that says the middle was cut, and its last characters. Answers 201 with the stored row {id, seq, kind, attestation}, an in-toto statement of the run whose recorder is the run's session and principal, and no person. Each result is a new row, and none is changed. Dispatch's own read of a completed CI-results run of the project's default repository writes results too, with no request and no token: each names that read as its recorder (session dispatch:ci-results-read, the principal of the run's workflow, and read, the run's repository, run_id and attempt), and GET lists the results of both writers alike.",
	Handler:     (*server).recordSpecCheckResult,
	// No Successor: a merge on main added this route after /api/v2's freeze, and it awaits its
	// /api/v2 route (testdata/v1-awaiting-v2-routes.txt), so its answers link GET /api/v2.

	// A CI job's result of a check of the spec files writes the results of the project its path
	// names, which must be the one project its results token names.
	WriteClass: scopeProject,
	// The one results-list route (refuseLimitedToken): it writes the result of the run the
	// broker minted that token for. A results token can also call caller-introspection routes.
	ResultsScope: true,
	Shape: routeShape{
		Status: http.StatusCreated, Response: model.SpecCheckResult{}, Request: specCheckResultInput{},
	},
})
