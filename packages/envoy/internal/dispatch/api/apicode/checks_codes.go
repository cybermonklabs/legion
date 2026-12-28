package apicode

import (
	"net/http"
)

var (
	CheckAmbiguous = both("CHECK_AMBIGUOUS", http.StatusConflict)
	CheckContended = both("CHECK_CONTENDED", http.StatusConflict)
	// CarrySourceHasNoPass refuses to carry a check result when the earlier commit has no standing
	// pass for the check's current revision.
	CarrySourceHasNoPass = both("CARRY_SOURCE_HAS_NO_PASS", http.StatusConflict)
	// CarrySourceNotInPullRequest refuses to carry a check result between commits that Dispatch does
	// not know as heads or former heads of the same open or merged pull request of the issue.
	CarrySourceNotInPullRequest = both("CARRY_SOURCE_NOT_IN_PULL_REQUEST", http.StatusConflict)
	// CheckCannotBeCarried refuses to carry a pass of a check whose subject is production or graph,
	// since either reads a live system and requires a new run and result.
	CheckCannotBeCarried = both("CHECK_CANNOT_BE_CARRIED", http.StatusConflict)
	CheckProvedByCI      = both("CHECK_PROVED_BY_CI", http.StatusConflict)
)

var (
	// InvalidCheckBranches refuses a document write that adds or changes a check's branches
	// attribute to an empty list or one with an invalid entry: a literal Git branch name or
	// <owner>/<repo>:<branch> with a valid GitHub owner and repository name, the repository's
	// name not ending in .git in any letter case, entries separated by whitespace. The error names
	// the block and, if present, the invalid name. This build creates branches, so a write may add
	// or change it in any document. A build at version 18
	// reads branches and creates none: there a write that adds branches to a document that does
	// not already hold it is refused earlier as INVALID_MARKDOWN (an element that build cannot
	// create yet). A markdown round trip without new_document is judged as a replacement over a
	// document that already holds what the text holds.
	InvalidCheckBranches = both("INVALID_CHECK_BRANCHES", http.StatusBadRequest)
	// InvalidCICheck caused by a recorded result other than ci_absent needs a new block ID:
	// the result belongs to the old check, so delete the old block.
	InvalidCICheck = both("INVALID_CI_CHECK", http.StatusBadRequest)
)

var (
	// IssueChecksNotPassing refuses to close an issue with a merged pull request while at least one
	// check of its Verification document does not pass for a reason other than a failed read.
	IssueChecksNotPassing = both("ISSUE_CHECKS_NOT_PASSING", http.StatusConflict)
	// IssueChecksUnreadable refuses to close an issue with a merged pull request when every check
	// of its Verification document that does not pass is one whose read failed. The caller can retry.
	IssueChecksUnreadable = both("ISSUE_CHECKS_UNREADABLE", http.StatusServiceUnavailable)
	// IssueChecksChanged asks the caller to retry a close when the inputs to the issue's
	// Verification checks keep changing during the close attempts.
	IssueChecksChanged = both("ISSUE_CHECKS_CHANGED", http.StatusServiceUnavailable)
	// IssueCloseBasisChanged refuses a close that would also change the pull requests that decide
	// the issue's Verification checks. Save the links, repository or parent separately before closing.
	IssueCloseBasisChanged = both("ISSUE_CLOSE_BASIS_CHANGED", http.StatusConflict)
)

var (
	// NegativeControlRequired is the 400 returned by a result write or dry run for a pass, of a
	// check of any when, whose negative_control is absent, empty or whitespace alone.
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
