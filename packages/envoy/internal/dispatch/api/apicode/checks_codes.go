package apicode

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
)

var (
	CheckAmbiguous              = both("CHECK_AMBIGUOUS", http.StatusConflict, "The check named is a check of more than one issue's Verification document. Name it with its full reference.")
	CheckContended              = both("CHECK_CONTENDED", http.StatusConflict, "The check was reworded, or its index or saved document version changed, at each attempt to record its result, so nothing was recorded. Read the check and retry.")
	CarrySourceHasNoPass        = both("CARRY_SOURCE_HAS_NO_PASS", http.StatusConflict, "The earlier commit has no standing pass of the check for its current revision, so there is no result to carry.")
	CarrySourceNotInPullRequest = both("CARRY_SOURCE_NOT_IN_PULL_REQUEST", http.StatusConflict, "The two commits are not known heads of the same open or merged pull request of the issue, so the result does not carry between them.")
	CarryRangeNotConfirmed      = both("CARRY_RANGE_NOT_CONFIRMED", http.StatusConflict, "Dispatch has no confirmation that the earlier pass reaches the pull request's current head through only destination merges. Run the check again if the range includes ordinary work.")
	CheckCannotBeCarried        = both("CHECK_CANNOT_BE_CARRIED", http.StatusConflict, "The check's subject is production or graph, which reads a live system, so its pass does not carry. Run it again and record a new result.")
	CarryByImplementer          = both("CARRY_BY_IMPLEMENTER", http.StatusConflict, "The session that carries the pass filed the accepted report that delivered the earlier commit to its pull request. The implementer does not authorize reuse of a pass for its own merge: the tester decides, or the reviewer where there is no tester, or the merger for its merge of the base.")
	CheckProvedByCI             = both("CHECK_PROVED_BY_CI", http.StatusConflict, "The check names a CI job, so CI proves it: an agent's result is recorded only when the job is absent at that commit, which Dispatch could not confirm here, and its pass does not carry.")
)

var (
	InvalidCheckBranches = both("INVALID_CHECK_BRANCHES", http.StatusBadRequest, "A document write sets a check's branches to an empty list, or to an entry that is neither a valid Git branch name nor a valid owner/repo:branch.")
	// InvalidCICheck caused by a recorded result other than ci_absent needs a new block ID:
	// the result belongs to the old check, so delete the old block.
	InvalidCICheck = both("INVALID_CI_CHECK", http.StatusBadRequest, "A document write gives a check a ci_check or ci_repo that breaks one of their rules; the error names the check and the rule. To make a check that already has a recorded result CI-proved, use a new block id and delete the old block.")
)

var (
	IssueChecksNotPassing = both(contracts.IssueChecksNotPassing, http.StatusConflict, "The issue has a merged pull request, and at least one check of its Verification document does not pass for a reason other than a failed read, so the issue does not close.")
	// IssueChecksUnreadable asks the client to retry when failed reads are the only reason to refuse the close.
	IssueChecksUnreadable = both(contracts.IssueChecksUnreadable, http.StatusServiceUnavailable, "The issue has a merged pull request, and every check of its Verification document that does not pass is one whose read failed. Retry the close.")
	// IssueChecksChanged asks for a retry when the stored inputs to the close keep changing.
	IssueChecksChanged = both(contracts.IssueChecksChanged, http.StatusServiceUnavailable, "The inputs to the issue's Verification checks changed while Dispatch read them for the close. Retry the close.")
	// IssueCloseBasisChanged asks the caller to save a change of comparison basis separately.
	IssueCloseBasisChanged = both(contracts.IssueCloseBasisChanged, http.StatusConflict, "The write would close the issue and also change the pull requests its Verification checks are compared with. Save the links, repository or parent first, then retry the close.")
)

var (
	NegativeControlRequired = both("NEGATIVE_CONTROL_REQUIRED", http.StatusBadRequest, "A pass names no negative_control, or one of white space alone: a pass states the control that breaks the behaviour it proves.")
)

var (
	ResultCommitUnknown = both("RESULT_COMMIT_UNKNOWN", http.StatusBadRequest, "No repository Dispatch reads for the issue holds the result's commit. Record the result once the commit is pushed, or link the issue to an open or merged pull request of the repository that holds it.")
	ResultContradicts   = both("RESULT_CONTRADICTS", http.StatusBadRequest, "A pass counts failed, skipped or excluded cases, and a pass counts none.")
	ResultIDInput       = both("RESULT_ID_INPUT", http.StatusBadRequest, "The result id in the path is not a whole UUID.")
	ResultInput         = both("RESULT_INPUT", http.StatusBadRequest, "The result's input is invalid: for example it names no check, its verdict is neither pass nor fail, its commit is not a commit id, or its role is not at most 32 characters of a-z, 0-9 and -.")
	ResultNotFound      = both("RESULT_NOT_FOUND", http.StatusNotFound, "No check result that the caller can see has the id the request names.")
	ResultRetracted     = both("RESULT_RETRACTED", http.StatusConflict, "The result was retracted already. Read the retraction that stands, and record a new result for the check.")
)

var (
	ResultSupersessionConflict  = v2Only("RESULT_SUPERSESSION_CONFLICT", http.StatusConflict, "The result already has a supersession explanation with different details, or its subject changed while Dispatch checked the branch. Read the result and retry the annotation.")
	ResultSupersessionForbidden = v2Only("RESULT_SUPERSESSION_FORBIDDEN", http.StatusForbidden, "The supersession explanation needs an independent reviewer: a signed-in person or a session proved by its credential. A newly recorded later measurement needs a verified author, and only a signed-in person reviews an older unverified result or attests to missing historical run branches.")
	ResultSupersessionInput     = v2Only("RESULT_SUPERSESSION_INPUT", http.StatusBadRequest, "The supersession's input or pair of measurements is invalid: for example the reason is too short, the measurements do not match in check words, subject, program, commit or repository, the named earlier result is not earlier, or their branches, environments or historical branch attestation break the route's rules.")
)

var (
	RetractionForbidden = both("RETRACTION_FORBIDDEN", http.StatusForbidden, "Only the session that recorded the result, the session that holds the issue's Dispatch claim, or a person retracts a result.")
	RetractionInput     = both("RETRACTION_INPUT", http.StatusBadRequest, "A retraction names no reason. The reason says why the result is wrong, and the retraction keeps it for every later reader.")
)

var (
	UnknownCheck = both("UNKNOWN_CHECK", http.StatusBadRequest, "The check named is no check of this issue's Verification document or of one above it, or its pin names a missing version or not the check's current words.")
)

var (
	ResultsScopeRequired = both("RESULTS_SCOPE_REQUIRED", http.StatusForbidden, "The credential is not a CI job's results token, and only that token writes the result of a check of the spec files.")

	CommitNotTheRuns = both("COMMIT_NOT_THE_RUNS", http.StatusForbidden, "The result names another commit than the one the token's CI run tested.")

	RepositoryNotTheProjects = both("REPOSITORY_NOT_THE_PROJECTS", http.StatusForbidden, "The repository of the token's CI run is not the project's default repository.")

	CheckRunNotTheRuns = both("CHECK_RUN_NOT_THE_RUNS", http.StatusForbidden, "Dispatch recorded the token's check run at another commit than the one its CI run tested.")

	// No route answers CheckRunNotShown: the spec-file results route takes a result's check run
	// from Dispatch's own record, and reads no check run from GitHub.
	CheckRunNotShown = v1Only("CHECK_RUN_NOT_SHOWN", http.StatusForbidden)
	SpecFilesRefused = both("SPEC_FILES_REFUSED", http.StatusConflict, "The spec files at the run's commit have a problem, so they hold no check to write a result for.")

	CheckNotInFiles = both("CHECK_NOT_IN_FILES", http.StatusConflict, "The spec files at the run's commit hold no check with that id.")

	CheckNotThisJobs = both("CHECK_NOT_THIS_JOBS", http.StatusConflict, "The run's workflow file does not show the token's check run to be a run of the check's job.")
	WorkflowNotShown = both("WORKFLOW_NOT_SHOWN", http.StatusConflict, "GitHub refuses Dispatch the read of the run's workflow file, which says whose job the check run is, and the same write is refused again.")
	// CheckRunUnreadable is Dispatch holding no readable record of the token's check run, and
	// FilesUnreadable and WorkflowUnreadable are GitHub not answering the read of the spec files or
	// the workflow file: the result was not judged, and the job writes it again.
	CheckRunUnreadable = both("CHECK_RUN_UNREADABLE", http.StatusServiceUnavailable, "Dispatch holds no readable record of the token's check run, so the result was not judged, and the job writes it again.")
	FilesUnreadable    = v1Only("FILES_UNREADABLE", http.StatusServiceUnavailable)
	WorkflowUnreadable = v1Only("WORKFLOW_UNREADABLE", http.StatusServiceUnavailable)

	// No route answers RunNotThePairs or the seven codes after it: a refused run is a record
	// (spec_check_run_reads.reason_code).
	RunNotThePairs = v1Only("RUN_NOT_THE_PAIRS", http.StatusForbidden)

	CallNotMains = v1Only("CALL_NOT_MAINS", http.StatusForbidden)

	CallerShapeRefused = v1Only("CALLER_SHAPE_REFUSED", http.StatusForbidden)

	ArtifactMissing = v1Only("ARTIFACT_MISSING", http.StatusConflict)

	ArtifactNotTheRuns = v1Only("ARTIFACT_NOT_THE_RUNS", http.StatusConflict)

	ArtifactExpired = v1Only("ARTIFACT_EXPIRED", http.StatusConflict)

	ArtifactNotItsDigest = v1Only("ARTIFACT_NOT_ITS_DIGEST", http.StatusConflict)
	ArtifactShapeRefused = v1Only("ARTIFACT_SHAPE_REFUSED", http.StatusConflict)
)
