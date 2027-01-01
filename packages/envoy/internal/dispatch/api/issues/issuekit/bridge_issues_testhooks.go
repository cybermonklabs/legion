//go:build testhooks

package issuekit

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type ActorDecodeCacheForTest = ActorDecodeCache

var ClaimBlockedByForTest = ClaimBlockedBy

var CloneActorForTest = cloneActor

const CloseOutcomeAlreadyClosedForTest = closeOutcomeAlreadyClosed

type ComponentsScanForTest = ComponentsScan

var ComponentsScanResolveForTest = ComponentsScan.Resolve

var ComponentsScanTargetsForTest = (*ComponentsScan).Targets

type CreateIssueInputForTest = CreateIssueInput

func CreateIssueInputWaitsForTest(v *CreateIssueInput) core.IssueWaitsInput { return v.waits }

func GithubExternalLinkLockKeyForTest(v *githubExternalLink) string { return v.lockKey }

var GithubLinkFormsForTest = githubLinkForms

var HoldClosedIssueForTest = holdClosedIssue

const IssueAdvancesColumnsForTest = IssueAdvancesColumns

var IssueAdvancesTermsAtCutForTest = issueAdvancesTermsAtCut

var IssueAdvancesTermsForTest = IssueAdvancesTerms

var IssueComponentsTermsAtCutForTest = IssueComponentsTermsAtCut

const IssueExternalLinksStatementForTest = IssueExternalLinksStatement

var IssueProgressLateralAtCutForTest = IssueProgressLateralAtCut

var IssueRowSelectForTest = issueRowSelect

var IssueStatusCaseForTest = IssueStatusCase

func IssueWriteResultAppendedForTest(v *IssueWriteResult) []*model.Event { return v.Appended }

func IssueWriteResultIssueForTest(v *IssueWriteResult) model.Issue { return v.Issue }

func IssueWriteResultPreviousLastSeqForTest(v *IssueWriteResult) int { return v.PreviousLastSeq }

func IssueWriteResultWroteForTest(v *IssueWriteResult) bool { return v.Wrote }

type JudgementFieldsForTest struct {
	Holder *model.IssueClaim
	Live   HolderLiveness
}

type JudgementForTest = Judgement

var LabelKeyForTest = LabelKey

func NewHolderLivenessForTest(f core.HolderLivenessFieldsForTest) *HolderLiveness {
	return &HolderLiveness{fetched: f.Fetched, holder: f.Holder}
}

func NewJudgementForTest(f JudgementFieldsForTest) *Judgement {
	return &Judgement{Holder: f.Holder, Live: f.Live}
}

func NewPersonRuleForTest(f core.PersonRuleFieldsForTest) *PersonRule {
	return &PersonRule{Forcible: f.Forcible, Override: f.Override}
}

var NormalizeLabelsForTest = NormalizeLabels

var ParkPlansStopForTest = ParkPlansStop

var ParseIssueDueDateForTest = parseIssueDueDate

type PersonRuleForTest = PersonRule

const PrioritiesLiveAtCutTermForTest = PrioritiesLiveAtCutTerm

type ProgressScanForTest = ProgressScan

var ProgressScanResolveForTest = (*ProgressScan).Resolve

var ProgressScanTargetsForTest = (*ProgressScan).Targets

const RepoLabelPrefixForTest = RepoLabelPrefix

var ResolveIssueWaitsForTest = resolveIssueWaits

var ScanIssueRowForTest = ScanIssueRow

const StatusChangeRuleSentenceForTest = StatusChangeRuleSentence

var StopCauseOfForTest = stopCauseOf

var WriteIssueComponentsForTest = writeIssueComponents

func VerifiedCloseDeploysForTest(read *verifiedCloseCheckRead, repo string) core.CloseDeploySampleForTest {
	return core.CloseDeploySampleForTestForAPI(read.comparisons.Deploys, repo)
}

func VerifiedCloseReadsExactBranchesForTest(read *verifiedCloseCheckRead) bool {
	return read.readsExactBranches()
}

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
