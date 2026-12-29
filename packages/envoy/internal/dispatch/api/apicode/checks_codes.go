package apicode

import (
	"net/http"
)

var (
	CheckAmbiguous              = both("CHECK_AMBIGUOUS", http.StatusConflict, "The check named is a check of more than one issue's Verification document. Name it with its full reference.")
	CheckContended              = both("CHECK_CONTENDED", http.StatusConflict, "The check was reworded, or its index or saved document version changed, at each attempt to record its result, so nothing was recorded. Read the check and retry.")
	CarrySourceHasNoPass        = both("CARRY_SOURCE_HAS_NO_PASS", http.StatusConflict, "The earlier commit has no standing pass of the check for its current revision, so there is no result to carry.")
	CarrySourceNotInPullRequest = both("CARRY_SOURCE_NOT_IN_PULL_REQUEST", http.StatusConflict, "The two commits are not known heads of the same open or merged pull request of the issue, so the result does not carry between them.")
	CheckCannotBeCarried        = both("CHECK_CANNOT_BE_CARRIED", http.StatusConflict, "The check's subject is production or graph, which reads a live system, so its pass does not carry. Run it again and record a new result.")
	CheckProvedByCI             = both("CHECK_PROVED_BY_CI", http.StatusConflict, "The check names a CI job, so CI proves it: an agent's result is recorded only when the job is absent at that commit, which Dispatch could not confirm here, and its pass does not carry.")
)

var (
	InvalidCheckBranches = both("INVALID_CHECK_BRANCHES", http.StatusBadRequest, "A document write sets a check's branches to an empty list, or to an entry that is neither a valid Git branch name nor a valid owner/repo:branch.")
	// InvalidCICheck caused by a recorded result other than ci_absent needs a new block ID:
	// the result belongs to the old check, so delete the old block.
	InvalidCICheck = both("INVALID_CI_CHECK", http.StatusBadRequest, "A document write gives a check a ci_check or ci_repo that breaks one of their rules; the error names the check and the rule. To make a check that already has a recorded result CI-proved, use a new block id and delete the old block.")
)

var (
	IssueChecksNotPassing = both("ISSUE_CHECKS_NOT_PASSING", http.StatusConflict, "The issue has a merged pull request, and at least one check of its Verification document does not pass for a reason other than a failed read, so the issue does not close.")
	// IssueChecksUnreadable asks the client to retry when failed reads are the only reason to refuse the close.
	IssueChecksUnreadable = both("ISSUE_CHECKS_UNREADABLE", http.StatusServiceUnavailable, "The issue has a merged pull request, and every check of its Verification document that does not pass is one whose read failed. Retry the close.")
	// IssueChecksChanged asks for a retry when the stored inputs to the close keep changing.
	IssueChecksChanged = both("ISSUE_CHECKS_CHANGED", http.StatusServiceUnavailable, "The inputs to the issue's Verification checks changed while Dispatch read them for the close. Retry the close.")
	// IssueCloseBasisChanged asks the caller to save a change of comparison basis separately.
	IssueCloseBasisChanged = both("ISSUE_CLOSE_BASIS_CHANGED", http.StatusConflict, "The write would close the issue and also change the pull requests its Verification checks are compared with. Save the links, repository or parent first, then retry the close.")
)

var (
	NegativeControlRequired = both("NEGATIVE_CONTROL_REQUIRED", http.StatusBadRequest, "A pass names no negative_control, or one of white space alone: a pass states the control that breaks the behaviour it proves.")
)

var (
	ResultCommitUnknown = both("RESULT_COMMIT_UNKNOWN", http.StatusBadRequest, "No repository Dispatch reads for the issue holds the result's commit. Record the result once the commit is pushed, or link the issue to an open or merged pull request of the repository that holds it.")
	ResultContradicts   = both("RESULT_CONTRADICTS", http.StatusBadRequest, "A pass counts failed, skipped or excluded cases, and a pass counts none.")
	ResultIDInput       = both("RESULT_ID_INPUT", http.StatusBadRequest, "The result id in the path is not a whole UUID.")
	ResultInput         = both("RESULT_INPUT", http.StatusBadRequest, "The result's input is invalid: for example it names no check, its verdict is neither pass nor fail, its commit is not a commit id, or its role is not at most 32 characters of a-z, 0-9 and -.")
	ResultNotFound      = both("RESULT_NOT_FOUND", http.StatusNotFound, "No check result has the id the request names.")
	ResultRetracted     = both("RESULT_RETRACTED", http.StatusConflict, "The result was retracted already. Read the retraction that stands, and record a new result for the check.")
)

var (
	RetractionForbidden = both("RETRACTION_FORBIDDEN", http.StatusForbidden, "Only the session that recorded the result, the session that holds the issue's Dispatch claim, or a person retracts a result.")
	RetractionInput     = both("RETRACTION_INPUT", http.StatusBadRequest, "A retraction names no reason. The reason says why the result is wrong, and the retraction keeps it for every later reader.")
)

var (
	UnknownCheck = both("UNKNOWN_CHECK", http.StatusBadRequest, "The check named is no check of this issue's Verification document or of one above it, or its pin names a missing version or not the check's current words.")
)

var (
	ResultsScopeRequired = v1Only("RESULTS_SCOPE_REQUIRED", http.StatusForbidden, "Only a CI job's results token writes the result of a spec check, and this request's credential is not one.")

	CommitNotTheRuns = v1Only("COMMIT_NOT_THE_RUNS", http.StatusForbidden, "The result is for another commit than the one the token's run tested.")

	RepositoryNotTheProjects = v1Only("REPOSITORY_NOT_THE_PROJECTS", http.StatusForbidden, "The run's repository is not the default repository of the project, or is the default repository of more than one project.")

	CheckRunNotTheRuns = v1Only("CHECK_RUN_NOT_THE_RUNS", http.StatusForbidden, "GitHub names the check run of the token or of a job for another commit than the run's.")

	CheckRunNotShown = v1Only("CHECK_RUN_NOT_SHOWN", http.StatusForbidden, "GitHub refuses Dispatch the token's check run for good, with 403 or 404: the App cannot see the run, or no such run exists, so the run is not proven.")
	SpecFilesRefused = v1Only("SPEC_FILES_REFUSED", http.StatusConflict, "The spec files at the run's commit break the spec graph's rules, so they hold no check to write a result for.")

	CheckNotInFiles = v1Only("CHECK_NOT_IN_FILES", http.StatusConflict, "The spec files at the run's commit hold no check with that id, or none for a test the job's report ran.")

	CheckNotThisJobs = v1Only("CHECK_NOT_THIS_JOBS", http.StatusConflict, "The check names another job than the run's, or the run's jobs do not say which job wrote the report.")
	WorkflowNotShown = v1Only("WORKFLOW_NOT_SHOWN", http.StatusConflict, "GitHub refuses Dispatch for good, with 403 or 404, the workflow file that says which job ran the check, so the result is not judged.")
	// CheckRunUnreadable, FilesUnreadable and WorkflowUnreadable are GitHub not answering the read of
	// the check run, the spec files or the workflow file: the result was not judged, and the job
	// writes it again.
	CheckRunUnreadable = v1Only("CHECK_RUN_UNREADABLE", http.StatusServiceUnavailable, "GitHub did not answer the read of the check run, so the result was not judged, and the job writes it again.")
	FilesUnreadable    = v1Only("FILES_UNREADABLE", http.StatusServiceUnavailable, "GitHub did not answer the read of the spec files, so the result was not judged, and the job writes it again.")
	WorkflowUnreadable = v1Only("WORKFLOW_UNREADABLE", http.StatusServiceUnavailable, "GitHub did not answer the read of the workflow file, so the result was not judged, and the job writes it again.")

	// No route answers RunNotThePairs or the seven codes after it: a refused run is a record
	// (spec_check_run_reads.reason_code).
	RunNotThePairs = v1Only("RUN_NOT_THE_PAIRS", http.StatusForbidden, "The run is neither a push run of .github/workflows/ci-results-push.yaml nor a scheduled run of .github/workflows/ci-results.yaml on main, the two kinds of run whose results Dispatch records.")

	CallNotMains = v1Only("CALL_NOT_MAINS", http.StatusForbidden, "The push run's referenced workflows name no call of its repository's .github/workflows/ci-results.yaml at refs/heads/main at a commit.")

	CallerShapeRefused = v1Only("CALLER_SHAPE_REFUSED", http.StatusForbidden, "The push run's .github/workflows/ci-results-push.yaml at its commit is not one job with read access to contents that calls the main branch's ci-results workflow, with at most a depth input and no other keys.")

	ArtifactMissing = v1Only("ARTIFACT_MISSING", http.StatusConflict, "GitHub lists no artifact spec-report--<job id>--<attempt> for the run's report job.")

	ArtifactNotTheRuns = v1Only("ARTIFACT_NOT_THE_RUNS", http.StatusConflict, "GitHub names the listed artifact of a job's report as an artifact of another run.")

	ArtifactExpired = v1Only("ARTIFACT_EXPIRED", http.StatusConflict, "GitHub lists the artifact of a job's report as expired, or answers it as gone.")

	ArtifactNotItsDigest = v1Only("ARTIFACT_NOT_ITS_DIGEST", http.StatusConflict, "The bytes of the artifact of a job's report do not match its digest.")
	ArtifactShapeRefused = v1Only("ARTIFACT_SHAPE_REFUSED", http.StatusConflict, "The artifact of a job's report is not a zip of the one file report.jsonl within the size limit, or that file is not a go test -json report.")
)
