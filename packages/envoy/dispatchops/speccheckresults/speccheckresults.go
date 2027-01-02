// Package speccheckresults declares the results of the checks of a project's spec files: their list at one
// commit, and the write with which a CI job adds one. Package checks of internal/dispatch/api holds the
// handlers (SpecCheckResultOperations), and package specresults the statements.
package speccheckresults

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("speccheckresults", routing.Policy{
	Resource: "spec-check-results",
	Kind:     routing.KindCollection,
	Key:      "{id}",
	Versions: routing.OnlyV2,
	Sight:    routing.SightPath,
})

var (
	undeclaredKey  = apicode.Refusal{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown}
	projectMissing = apicode.Refusal{Condition: apicode.ProjectMissing, Code: apicode.ProjectNotFound}
)

var List = routing.Declare(Operations, routing.Operation[ListInput, ListAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/projects/{key}/spec-check-results",
		Description: "Every result of a check of the spec files at ?commit= (required, " + commitid.Words + ", else 400 " +
			"INVALID_QUERY), of ?check= alone when given, whether a CI job wrote it with its results token (POST) or " +
			"Dispatch's former CI-results reader wrote it, whose recorder names the run it read (recorder.read). Each item is {id, seq, kind, attestation}, newest first by seq, Dispatch's record " +
			"order. limit 1 to 200 (default 50) and offset; no item for a commit with no result. 404 " +
			"PROJECT_NOT_FOUND for a project that does not exist. A results token is refused it.",
	},
	Policy: routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn},
		Read:   routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
		Refusals: []apicode.Refusal{
			undeclaredKey,
			{Condition: apicode.LimitOutOfBounds, Code: apicode.InvalidLimit},
			{Condition: apicode.OffsetOutOfBounds, Code: apicode.InvalidOffset},
			projectMissing,
			{Condition: apicode.SpecReadCommitInvalid, Code: apicode.InvalidQuery},
		},
	},
})

const proofText = "Dispatch reads the rest from the token, from its own record of the run's check run and from .dispatch/spec at the run's commit: commit must be the run's (403 COMMIT_NOT_THE_RUNS), the run's repository must be the project's default repository, the two names compared without case (403 REPOSITORY_NOT_THE_PROJECTS), Dispatch's CI record must hold the run's check run (503 CHECK_RUN_UNREADABLE until it does, and the job writes the result again) at that commit (403 CHECK_RUN_NOT_THE_RUNS), the graph logic must take the files as spec-check does (409 SPEC_FILES_REFUSED naming the first problem), and the files must hold the check (409 CHECK_NOT_IN_FILES) with its job the check run's job, as the workflow file the run's job ran shows it, read at the commit of that file that ran (the token's job_workflow_sha), which for a run of a branch that calls the default branch's file is not the commit the run tested (409 CHECK_NOT_THIS_JOBS saying why not; 409 WORKFLOW_NOT_SHOWN when GitHub answers 403 or 404 for that file): a check run named exactly the check's job is that job's only where the file has one job of that name, with no matrix, and no matrix job whose leg can make the name; a name that is the job's name and a leg in parentheses is a leg of that job only where the file makes the job a matrix job, no job with no matrix has the name and no other matrix job's leg can make it; GitHub names the check run of a job of a called workflow `<calling job> / <job>`, so a name is read whole and after each \" / \", and is the job's only where one reading passes those two rules and no job of the file makes another reading; a job named by an expression leaves every name unproven."

const keptText = "A result keeps 2000 characters of observed: a longer text is its first 500 characters, a line that says the middle was cut, and its last characters. Answers 201 with the stored row {id, seq, kind, attestation}, an in-toto statement of the run whose recorder is the run's session and principal, and no person. Each result is a new row, and none is changed. Results that Dispatch's former CI-results reader wrote, with no request and no token, each name its read of a run as their recorder (session dispatch:ci-results-read, the principal of the run's workflow, and read, the run's repository, run_id and attempt), and GET lists the results of both writers alike."

var Record = routing.Declare(Operations, routing.Operation[RecordInput, RecordAnswer]{
	Huma: huma.Operation{
		Method:        http.MethodPost,
		Path:          "/projects/{key}/spec-check-results",
		DefaultStatus: http.StatusCreated,
		Description: "Record one result of one check of the spec files, written by the CI job that ran it {commit, check, " +
			"verdict, observed}: only a results token, which the secrets broker mints for one GitHub Actions run, writes it " +
			"(403 RESULTS_SCOPE_REQUIRED for every other credential). A commit that is no commit id, a blank check or a " +
			"verdict that is none of pass, fail and could_not_run is 400 RESULT_INPUT, and a member the body does not " +
			"declare is ignored, except role in any case, which is 400 RESULT_INPUT, logged as each refusal of a body that names role. A results token writes the results of the project it names alone: any other project's path " +
			"is 403 PROJECT_SCOPE, whether or not that project exists, and a person who may not see the project is answered " +
			"404 PROJECT_NOT_FOUND. " +
			proofText + " 502 GITHUB_UNREADABLE when GitHub does not answer the read of the spec files or the " +
			"workflow file: the result was not judged, and the job writes it again. " +
			keptText,
	},
	Policy: routing.Policy{
		Caller:               routing.Caller{Kind: routing.CallerResultsToken},
		Scope:                routing.ScopeProject,
		ProjectOf:            routing.ProjectPathProject,
		ProjectScopedCallers: true,
		ResultsScope:         true,
		Refusals: []apicode.Refusal{
			undeclaredKey, projectMissing,
			{Condition: apicode.GitHubReadFailed, Code: apicode.GitHubUnreadable},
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
	},
})

type ListInput struct {
	routing.Chain
	Key    string `path:"key"`
	Commit string `query:"commit" required:"true"`
	Check  string `query:"check"`
	routing.PageQuery
}

type ListAnswer struct {
	Body dispatchwire.Page[model.SpecCheckResult]
}

type RecordInput struct {
	routing.Chain
	Key  string `path:"key"`
	Body SpecCheckResultInput
}

type SpecCheckResultInput struct {
	Commit   string `json:"commit" required:"true"`
	Check    string `json:"check" required:"true"`
	Verdict  string `json:"verdict" required:"true"`
	Observed string `json:"observed"`
}

type RecordAnswer struct{ Body model.SpecCheckResult }
