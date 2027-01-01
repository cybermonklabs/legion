package apicode

var (
	CloseCheckStandsFailed = Condition{"verified close of an issue with a current check whose fail stands"}
	CloseCheckNotPassed    = Condition{"verified close of an issue with a current check that has no standing pass"}
)

var (
	ResultMissing = shared("result missing", ResultNotFound)
)

var (
	// IssueChecksUnpassed means another kind of non-passing answer makes a close non-retryable.
	IssueChecksUnpassed = Condition{"the issue has a merged pull request and a check of its Verification document does not pass for a reason other than a failed read"}
	// IssueChecksUnread means every non-passing answer is missing because its read failed.
	IssueChecksUnread = Condition{"the issue has a merged pull request and each check of its Verification document that does not pass is one whose read failed"}
	// IssueCloseChecksChanged means the stored inputs moved on every close attempt.
	IssueCloseChecksChanged = Condition{"the stored inputs to the issue's Verification checks changed during every close attempt"}
	// IssueCloseBasisMoves means the request would change which pull requests decide the checks.
	IssueCloseBasisMoves = Condition{"closing the issue and changing the pull requests that decide its Verification checks in the same write"}
)

var (
	// CheckMissing is a result's check that names no check block of the issue's Verification
	// document or of an ancestor's.
	CheckMissing = Condition{"check missing"}
	// CheckRefAmbiguous is a result's check named by a block id that is not unique among them.
	CheckRefAmbiguous = Condition{"check reference ambiguous"}
)

var (
	// ResultCommitUnheld is a result's commit that no repository it may be of holds.
	ResultCommitUnheld = Condition{"result commit held by no repository"}
)

var (
	// CICheckRuleBroken is a check block a write puts into a document that carries ci_check and
	// breaks one of the rules of a check CI proves, or that carries ci_repo with a value
	// that is not one GitHub owner/repo. Repository applicability needs no ci_check.
	CICheckRuleBroken = Condition{"ci check rule broken"}
	// CheckBranchesInvalid is a check block a write puts into a document, or changes, whose
	// branches attribute names no branch or a name git does not take as a branch name.
	CheckBranchesInvalid = Condition{"check branches invalid"}
)

var (
	ResultInputInvalid               = Condition{"result input invalid"}
	ResultCountsContradict           = Condition{"result counts contradict its verdict"}
	ResultOfCICheck                  = Condition{"result of a check CI proves"}
	CarrySourceWithoutStandingPass   = Condition{"no standing pass at the earlier commit"}
	CarryCommitsNotOnSamePullRequest = Condition{"commits not on the same open or merged pull request"}
	CarryOfLiveCheck                 = Condition{"carry of a check that reads a live system"}
	CarryOfTestDeclaredCheck         = Condition{"carry of a check that a test declares"}
	// CarryByItsImplementer is a carry whose session filed the accepted report that delivered the
	// earlier commit to its pull request: the implementer cannot authorize reuse for its own merge.
	CarryByItsImplementer = Condition{"carry by the session whose report delivered the earlier commit"}
	// ResultPassWithoutNegativeControl is a pass, of a check of any when, whose negative_control
	// is absent, empty or whitespace alone.
	ResultPassWithoutNegativeControl = Condition{"pass with no negative control"}
	CheckReworded                    = Condition{"check reworded while its result was written"}
	ResultRetractedBefore            = Condition{"result retracted before"}
	RetractionByOther                = Condition{"retraction by a caller the result is not open to"}
	RetractionReasonBlank            = Condition{"retraction reason blank"}
	ResultSupersessionInvalid        = Condition{"supersession input or pair invalid"}
	ResultSupersessionReviewer       = Condition{"supersession without independent reviewer identity"}
	ResultSupersessionAlreadySet     = Condition{"supersession already recorded with different details"}
)

var (
	CIVerificationQueryInvalid = Condition{"ci verification query invalid"}
	// CIVerificationNotFound is an issue of GET /api/v2/ci-verification that the caller may not see,
	// one whose repository is not the repository the request names, or a head with no CI record.
	CIVerificationNotFound = Condition{"ci verification context or head not found"}
)

// The conditions of POST /api/v2/results, which takes a result of one kind: a CI run's test report
// (kind test_report) yet.
var (
	ResultKindNotTaken   = Condition{"a result that names no kind, or a kind other than test_report"}
	ResultProjectUnnamed = Condition{"a result whose body names no project"}
	ResultDryRunNotTaken = Condition{"a test report whose body asks for a dry run, which a test report does not have"}
)

// The conditions of POST /api/v2/results' kind test_report, which takes a CI run's test report.
var (
	TestReportNeedsResultsToken   = Condition{"a test report sent with a credential that is not a CI job's results token"}
	TestReportInputInvalid        = Condition{"a test report whose repository, commit, run, attempt, kind, event or parents are malformed"}
	TestReportListIncomplete      = Condition{"a test report with no declaration list, or one that is not complete or cannot be read"}
	TestReportCommitNotTheTokens  = Condition{"a test report whose commit is not the commit the results token names"}
	TestReportRunNotTheTokens     = Condition{"a test report whose repository, run, attempt or event is not the results token's"}
	TestReportRepositoryElsewhere = Condition{"a test report from a repository that is not the project's default repository"}
	TestReportSourceNotAllowed    = Condition{"a test report from a run that the repository's settings and Dispatch's records do not let report"}
	TestReportCheckRunUnrecorded  = Condition{"a pull request's test report whose check run Dispatch has not recorded yet"}
	TestReportCheckRunElsewhere   = Condition{"a pull request's test report whose check run Dispatch recorded on another head than the merge commit's second parent"}
	TestReportUnbound             = Condition{"a test report whose pull request head or merge group commit Dispatch has not recorded yet"}
)
