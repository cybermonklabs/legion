package apicode

import (
	"net/http"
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
	// InvalidCICheck names the block and the first rule its ci_check or ci_repo breaks
	// (docs.CICheckRuleIn, docs.ciRepoRule and docs.introducedCIChecks). To make a check with a
	// recorded result CI-proved, use a new block ID and delete the old block. A check's ci_repo
	// names the repository at whose pull request heads Dispatch reads the check (for a CI-derived
	// check, the repository whose CI runs ci_check) and needs no ci_check, so it derives no CI
	// result on its own. Edits return this code directly, not [InvalidOp]. Browser writes repair
	// CI derivation and repository scope independently (docs.reconcileCICheckBlocks). A write
	// may not give a block a ci_check naming ci-ok (ci-ok, or ci-ok (<why>), contracts.NamesCIOK)
	// that the document before the write did not hold on it (docs.ciCheckRuleCIOK); settlement
	// removes each such ci_check that the document's newest version written before
	// contracts.CIOKEvidenceEnd did not hold, whoever wrote it.
	InvalidCICheck = both("INVALID_CI_CHECK", http.StatusBadRequest)
)

var (
	// IssueChecksNotPassing refuses a close while a merged issue has a check that does not pass.
	IssueChecksNotPassing = both("ISSUE_CHECKS_NOT_PASSING", http.StatusConflict)
	// IssueChecksUnreadable asks the client to retry when failed reads are the only reason to refuse the close.
	IssueChecksUnreadable = both("ISSUE_CHECKS_UNREADABLE", http.StatusServiceUnavailable)
	// IssueChecksChanged asks for a retry when the stored inputs to the close keep changing.
	IssueChecksChanged = both("ISSUE_CHECKS_CHANGED", http.StatusServiceUnavailable)
	// IssueCloseBasisChanged asks the caller to save a change of comparison basis separately.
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
	// The refusals of POST /api/v1/projects/{key}/results, a CI job's write of the result of a
	// check of the spec files (spec_results.go): a route a merge on main added after /api/v2's
	// freeze, which awaits its /api/v2 route (testdata/v1-awaiting-v2-routes.txt), so only
	// /api/v1 answers them until that route lands. Its body's refusal is the issue results
	// write's own RESULT_INPUT (ResultInput).
	//
	// ResultsScopeRequired refuses a credential but a CI job's results token.
	ResultsScopeRequired = v1Only("RESULTS_SCOPE_REQUIRED", http.StatusForbidden)
	// CommitNotTheRuns refuses a result for another commit than the one the token's run tested.
	CommitNotTheRuns = v1Only("COMMIT_NOT_THE_RUNS", http.StatusForbidden)
	// RepositoryNotTheProjects refuses a run of a repository that is not the project's default
	// repository.
	RepositoryNotTheProjects = v1Only("REPOSITORY_NOT_THE_PROJECTS", http.StatusForbidden)
	// CheckRunNotTheRuns refuses a token whose recorded check run names another commit.
	CheckRunNotTheRuns = v1Only("CHECK_RUN_NOT_THE_RUNS", http.StatusForbidden)
	// CheckRunNotShown is the former response when GitHub refused the check-run lookup.
	CheckRunNotShown = v1Only("CHECK_RUN_NOT_SHOWN", http.StatusForbidden)
	// SpecFilesRefused refuses a result at a commit whose spec files the graph logic refuses
	// (specgraph.Judge): such files hold no check to write a result for.
	SpecFilesRefused = v1Only("SPEC_FILES_REFUSED", http.StatusConflict)
	// CheckNotInFiles refuses a check the spec files at the run's commit do not hold.
	CheckNotInFiles = v1Only("CHECK_NOT_IN_FILES", http.StatusConflict)
	// CheckNotThisJobs refuses a check whose test part names another job than the run's.
	CheckNotThisJobs = v1Only("CHECK_NOT_THIS_JOBS", http.StatusConflict)
	// WorkflowNotShown refuses a check run whose job only the workflow file the run's job ran says,
	// where GitHub refuses Dispatch that file for good, with its 403 or 404.
	WorkflowNotShown = v1Only("WORKFLOW_NOT_SHOWN", http.StatusConflict)
	// CheckRunUnreadable asks the writer to retry when Dispatch cannot read a check-run record.
	// FilesUnreadable and WorkflowUnreadable ask it to retry a GitHub file read.
	CheckRunUnreadable = v1Only("CHECK_RUN_UNREADABLE", http.StatusServiceUnavailable)
	FilesUnreadable    = v1Only("FILES_UNREADABLE", http.StatusServiceUnavailable)
	WorkflowUnreadable = v1Only("WORKFLOW_UNREADABLE", http.StatusServiceUnavailable)

	// These codes identify historical refusals in spec_check_run_reads.reason_code.
	//
	// RunNotThePairs marks a run outside the workflow, event and branch pairs of the former reader.
	RunNotThePairs = v1Only("RUN_NOT_THE_PAIRS", http.StatusForbidden)
	// CallNotMains marks a push run whose referenced workflows named no call of the reporting
	// workflow at the required ref and commit.
	CallNotMains = v1Only("CALL_NOT_MAINS", http.StatusForbidden)
	// CallerShapeRefused marks a push workflow whose call to the reporting workflow was invalid.
	CallerShapeRefused = v1Only("CALLER_SHAPE_REFUSED", http.StatusForbidden)
	// ArtifactMissing marks a run whose reporting job had no artifact for its attempt.
	ArtifactMissing = v1Only("ARTIFACT_MISSING", http.StatusConflict)
	// ArtifactNotTheRuns marks a run whose listed report artifact belonged to another run.
	ArtifactNotTheRuns = v1Only("ARTIFACT_NOT_THE_RUNS", http.StatusConflict)
	// ArtifactExpired marks a run whose report artifact had expired or was gone.
	ArtifactExpired = v1Only("ARTIFACT_EXPIRED", http.StatusConflict)
	// ArtifactNotItsDigest marks a run whose report artifact failed its SHA-256 digest check.
	ArtifactNotItsDigest = v1Only("ARTIFACT_NOT_ITS_DIGEST", http.StatusConflict)
	// ArtifactShapeRefused marks a run whose report artifact failed the ZIP or report format check.
	ArtifactShapeRefused = v1Only("ARTIFACT_SHAPE_REFUSED", http.StatusConflict)
)
