//go:build testhooks

package issuekit

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

func NewHolderLivenessForTest(f core.HolderLivenessFieldsForTest) *HolderLiveness {
	return &HolderLiveness{fetched: f.Fetched, holder: f.Holder}
}

func NewJudgementForTest(f JudgementFieldsForTest) *Judgement {
	return &Judgement{Holder: f.Holder, Live: f.Live}
}

func NewPersonRuleForTest(f core.PersonRuleFieldsForTest) *PersonRule {
	return &PersonRule{Forcible: f.Forcible, Override: f.Override}
}

var ParkPlansStopForTest = ParkPlansStop

var ParseIssueDueDateForTest = ParseIssueDueDate

type PersonRuleForTest = PersonRule

const ParentKeyReadForTest = parentKeyRead

const PrioritiesLiveAtCutTermForTest = PrioritiesLiveAtCutTerm

type ProgressScanForTest = ProgressScan

var ProgressScanResolveForTest = (*ProgressScan).Resolve

var ProgressScanTargetsForTest = (*ProgressScan).Targets

const RepoLabelPrefixForTest = core.RepoLabelPrefix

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

// RenumberingCommitForTest sets, in tx, the lock_timeout under which a move that gives other issues
// new ranks commits, as that move does right before its commit.
func RenumberingCommitForTest(ctx context.Context, clock clock.Clock, tx pgx.Tx) error {
	_, window := newRenumberWindow(ctx, clock)
	defer window.finish()
	if err := window.planned(true); err != nil {
		return err
	}
	return window.commit(ctx, tx)
}
