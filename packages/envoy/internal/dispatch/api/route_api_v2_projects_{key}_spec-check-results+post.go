package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/projects/{key}/spec-check-results", Auth: authAny, Versions: onlyV2,
		Description: "Record one result of one check of the spec files, written by the CI job that ran it " +
			"{commit, check, verdict, observed}: only a results token, which the secrets broker mints for one GitHub " +
			"Actions run, writes it, and every other credential is 403 RESULTS_SCOPE_REQUIRED before the body is read. " +
			"Dispatch reads the rest from the token, from GitHub and from .dispatch/spec at the run's commit, never " +
			"from the body: commit must be the run's (403 COMMIT_NOT_THE_RUNS), the run's repository must be the " +
			"project's default repository, in any case and under the name the repository has now (403 " +
			"REPOSITORY_NOT_THE_PROJECTS), GitHub must name the run's check run at that commit (403 " +
			"CHECK_RUN_NOT_THE_RUNS; 403 CHECK_RUN_NOT_SHOWN where GitHub refuses Dispatch the read for good), the " +
			"spec files at that commit must hold no problem (409 SPEC_FILES_REFUSED) and must hold the check (409 " +
			"CHECK_NOT_IN_FILES), and the workflow file the run's job ran must show the check run to be a run of the " +
			"check's job, read at the commit of that file that ran (the token's job_workflow_sha), which for a run of a " +
			"branch that calls the default branch's file is not the commit the run tested; GitHub names the check run " +
			"of a job of a called workflow `<calling job> / <job>`, so a name is read whole and after each \" / \" " +
			"(409 CHECK_NOT_THIS_JOBS; 409 WORKFLOW_NOT_SHOWN where GitHub refuses Dispatch that " +
			"file for good). A read of GitHub that did not answer is 502 GITHUB_UNREADABLE: the result was not " +
			"judged, and the job writes it again. A results token names one project and writes that project's results " +
			"alone, so every other project's path is 403 PROJECT_SCOPE, the path of a project that does not exist " +
			"included. Any other token scoped to one project gets 403 PROJECT_SCOPE for a project that does not exist " +
			"and for a private project that it does not name. Any other caller gets 404 PROJECT_NOT_FOUND for a " +
			"project that does not exist, before it is refused 403 RESULTS_SCOPE_REQUIRED. Answers 201 {id, seq, " +
			"commit, check, kind, attestation}, the result stored as an in-toto statement of the run: each result is " +
			"a record of its own, which nothing updates or deletes.",
		Handler:  s.recordSpecCheckResultV2,
		Resource: "spec-check-results", Kind: kindCollection, Key: "{id}",
		Body:  requestBody{Kind: bodyJSON, Type: specCheckResultInput{}},
		Shape: routeShape{Status: http.StatusCreated, Response: specCheckResultV2{}},
		// A CI job's result of a check of the spec files writes the results of the project its
		// path names, which must be the one project its results token names.
		Scope: scopeProject, ProjectOf: projectPathProject,
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, projectMissingRefusal, resultInputInvalidRefusal, gitHubReadFailedRefusal,
			{Condition: apicode.CredentialNotAResultsToken, Code: apicode.ResultsScopeRequired},
			{Condition: apicode.ResultCommitNotTheRuns, Code: apicode.CommitNotTheRuns},
			{Condition: apicode.RunRepositoryNotTheProjects, Code: apicode.RepositoryNotTheProjects},
			{Condition: apicode.CheckRunOfAnotherCommit, Code: apicode.CheckRunNotTheRuns},
			{Condition: apicode.CheckRunUnshown, Code: apicode.CheckRunNotShown},
			{Condition: apicode.SpecFilesProblematic, Code: apicode.SpecFilesRefused},
			{Condition: apicode.CheckNotInSpecFiles, Code: apicode.CheckNotInFiles},
			{Condition: apicode.CheckRunNotTheChecksJob, Code: apicode.CheckNotThisJobs},
			{Condition: apicode.WorkflowFileUnshown, Code: apicode.WorkflowNotShown},
		},
	}
})
