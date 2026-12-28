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
	// ResultIDInput refuses a result's {id} in a path that is no whole uuid.
	ResultIDInput   = both("RESULT_ID_INPUT", http.StatusBadRequest)
	ResultInput     = both("RESULT_INPUT", http.StatusBadRequest)
	ResultNotFound  = both("RESULT_NOT_FOUND", http.StatusNotFound)
	ResultRetracted = both("RESULT_RETRACTED", http.StatusConflict)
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
	// CheckRunNotTheRuns refuses a token whose check run GitHub names for another commit.
	CheckRunNotTheRuns = v1Only("CHECK_RUN_NOT_THE_RUNS", http.StatusForbidden)
	// CheckRunNotShown refuses a token whose check run GitHub refuses Dispatch for good, with its
	// 403 or 404: the App cannot see the run, or no such run exists, so the run is not proven.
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
	// CheckRunUnreadable, FilesUnreadable and WorkflowUnreadable are GitHub not answering the
	// read of the check run, the spec files or the workflow file: the result was not judged, and
	// the job writes it again.
	CheckRunUnreadable = v1Only("CHECK_RUN_UNREADABLE", http.StatusServiceUnavailable)
	FilesUnreadable    = v1Only("FILES_UNREADABLE", http.StatusServiceUnavailable)
	WorkflowUnreadable = v1Only("WORKFLOW_UNREADABLE", http.StatusServiceUnavailable)

	// The refusals Dispatch's own read of a CI-results run records (delivery.CIResults.Read, which
	// keeps the code in spec_check_run_reads.reason_code with words that name what GitHub's record
	// of the run showed), beside the codes above whose condition the read holds a run to as the
	// results route holds a token's run: REPOSITORY_NOT_THE_PROJECTS, CHECK_RUN_NOT_THE_RUNS,
	// SPEC_FILES_REFUSED, CHECK_NOT_IN_FILES and CHECK_NOT_THIS_JOBS. No route answers these: a
	// refused run is a record, and the read answers no request. Each is declared as a /api/v1 code
	// beside its kin, at the status the results route answers a refusal of that kind with: 403 for
	// a run whose results Dispatch does not take, as COMMIT_NOT_THE_RUNS is, and 409 for a job's
	// artifact that is not the report the job uploaded, as CHECK_NOT_IN_FILES is.
	//
	// RunNotThePairs refuses a run whose path, event and branch are neither of the two pairs whose
	// runs Dispatch records: a push run of .github/workflows/ci-results-push.yaml, and a scheduled
	// run of .github/workflows/ci-results.yaml on main.
	RunNotThePairs = v1Only("RUN_NOT_THE_PAIRS", http.StatusForbidden)
	// CallNotMains refuses a push run whose referenced workflows name no call of its repository's
	// .github/workflows/ci-results.yaml at refs/heads/main, at a commit.
	CallNotMains = v1Only("CALL_NOT_MAINS", http.StatusForbidden)
	// CallerShapeRefused refuses a push run whose .github/workflows/ci-results-push.yaml at the
	// run's commit does not have the shape delivery's callerShape documents.
	CallerShapeRefused = v1Only("CALLER_SHAPE_REFUSED", http.StatusForbidden)
	// ArtifactMissing refuses a run whose reporting job has no artifact
	// spec-report--<job id>--<attempt>.
	ArtifactMissing = v1Only("ARTIFACT_MISSING", http.StatusConflict)
	// ArtifactNotTheRuns refuses a run whose listed artifact of a job's report GitHub names as an
	// artifact of another run.
	ArtifactNotTheRuns = v1Only("ARTIFACT_NOT_THE_RUNS", http.StatusConflict)
	// ArtifactExpired refuses a run whose artifact of a job's report GitHub lists as expired, or
	// answers as gone.
	ArtifactExpired = v1Only("ARTIFACT_EXPIRED", http.StatusConflict)
	// ArtifactNotItsDigest refuses a run whose artifact of a job's report has bytes that are not its
	// sha256 digest, or a digest that is no sha256.
	ArtifactNotItsDigest = v1Only("ARTIFACT_NOT_ITS_DIGEST", http.StatusConflict)
	// ArtifactShapeRefused refuses a run whose artifact of a job's report is not a zip of the one
	// file report.jsonl within the bound, a go test -json report.
	ArtifactShapeRefused = v1Only("ARTIFACT_SHAPE_REFUSED", http.StatusConflict)
)
