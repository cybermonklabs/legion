package apicode

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
)

var (
	CheckAmbiguous              = both("CHECK_AMBIGUOUS", http.StatusConflict)
	CheckContended              = both("CHECK_CONTENDED", http.StatusConflict)
	CarrySourceHasNoPass        = both("CARRY_SOURCE_HAS_NO_PASS", http.StatusConflict)
	CarrySourceNotInPullRequest = both("CARRY_SOURCE_NOT_IN_PULL_REQUEST", http.StatusConflict)
	CheckCannotBeCarried        = both("CHECK_CANNOT_BE_CARRIED", http.StatusConflict)
	CheckProvedByCI             = both("CHECK_PROVED_BY_CI", http.StatusConflict)
)

var (
	InvalidCheckBranches = both("INVALID_CHECK_BRANCHES", http.StatusBadRequest)
	// InvalidCICheck caused by a recorded result other than ci_absent needs a new block ID:
	// the result belongs to the old check, so delete the old block.
	InvalidCICheck = both("INVALID_CI_CHECK", http.StatusBadRequest)
)

var (
	IssueChecksNotPassing = both(contracts.IssueChecksNotPassing, http.StatusConflict)
	// IssueChecksUnreadable asks the client to retry when failed reads are the only reason to refuse the close.
	IssueChecksUnreadable = both(contracts.IssueChecksUnreadable, http.StatusServiceUnavailable)
	// IssueChecksChanged asks for a retry when the stored inputs to the close keep changing.
	IssueChecksChanged = both(contracts.IssueChecksChanged, http.StatusServiceUnavailable)
	// IssueCloseBasisChanged asks the caller to save a change of comparison basis separately.
	IssueCloseBasisChanged = both(contracts.IssueCloseBasisChanged, http.StatusConflict)
)

var (
	NegativeControlRequired = both("NEGATIVE_CONTROL_REQUIRED", http.StatusBadRequest)
)

var (
	ResultCommitUnknown = both("RESULT_COMMIT_UNKNOWN", http.StatusBadRequest)
	ResultContradicts   = both("RESULT_CONTRADICTS", http.StatusBadRequest)
	ResultIDInput       = both("RESULT_ID_INPUT", http.StatusBadRequest)
	ResultInput         = both("RESULT_INPUT", http.StatusBadRequest)
	ResultNotFound      = both("RESULT_NOT_FOUND", http.StatusNotFound)
	ResultRetracted     = both("RESULT_RETRACTED", http.StatusConflict)
)

var (
	ResultSupersessionConflict  = v2Only("RESULT_SUPERSESSION_CONFLICT", http.StatusConflict)
	ResultSupersessionForbidden = v2Only("RESULT_SUPERSESSION_FORBIDDEN", http.StatusForbidden)
	ResultSupersessionInput     = v2Only("RESULT_SUPERSESSION_INPUT", http.StatusBadRequest)
)

var (
	RetractionForbidden = both("RETRACTION_FORBIDDEN", http.StatusForbidden)
	RetractionInput     = both("RETRACTION_INPUT", http.StatusBadRequest)
)

var (
	UnknownCheck = both("UNKNOWN_CHECK", http.StatusBadRequest)
)

var (
	ResultsScopeRequired = v1Only("RESULTS_SCOPE_REQUIRED", http.StatusForbidden)

	CommitNotTheRuns = v1Only("COMMIT_NOT_THE_RUNS", http.StatusForbidden)

	RepositoryNotTheProjects = v1Only("REPOSITORY_NOT_THE_PROJECTS", http.StatusForbidden)

	CheckRunNotTheRuns = v1Only("CHECK_RUN_NOT_THE_RUNS", http.StatusForbidden)

	CheckRunNotShown = v1Only("CHECK_RUN_NOT_SHOWN", http.StatusForbidden)
	SpecFilesRefused = v1Only("SPEC_FILES_REFUSED", http.StatusConflict)

	CheckNotInFiles = v1Only("CHECK_NOT_IN_FILES", http.StatusConflict)

	CheckNotThisJobs = v1Only("CHECK_NOT_THIS_JOBS", http.StatusConflict)
	WorkflowNotShown = v1Only("WORKFLOW_NOT_SHOWN", http.StatusConflict)
	// CheckRunUnreadable, FilesUnreadable and WorkflowUnreadable are GitHub not answering the read of
	// the check run, the spec files or the workflow file: the result was not judged, and the job
	// writes it again.
	CheckRunUnreadable = v1Only("CHECK_RUN_UNREADABLE", http.StatusServiceUnavailable)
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
