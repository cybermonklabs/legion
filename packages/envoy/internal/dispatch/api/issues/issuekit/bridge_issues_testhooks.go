//go:build testhooks

package issuekit

import (
	apicontext "context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/delivery"
	apidisplaymodel "github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type ActorDecodeCacheForTest = ActorDecodeCache

var ClaimBlockedByForTest = ClaimBlockedBy

var CloneActorForTest = cloneActor

var CloseCheckReasonForTest = closeCheckReason

const CloseOutcomeAlreadyClosedForTest = closeOutcomeAlreadyClosed

func CloseViewDeploysForTest(v *closeView) map[string]checkkit.CurrentDeploysAnswer { return v.deploys }

var CloseViewFactsOfForTest = (*closeView).factsOf

type CloseViewFieldsForTest struct {
	Asked          checkkit.CloseKeySet
	CloseStatement closeStatement
}

type CloseViewForTest = closeView

func CloseViewInputsForTest(v *closeView) *checkkit.CloseInputsRow { return &v.inputs }

var CloseViewInputsOfForTest = closeView.inputsOf

func CloseViewStoredForTest(v *closeView) **checkkit.CloseCI { return &v.stored }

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

func NewCloseStatementForTest(f core.CloseStatementFieldsForTest) *closeStatement {
	return &closeStatement{snapshot: f.Snapshot}
}

func NewCloseViewForTest(f CloseViewFieldsForTest) *closeView {
	return &closeView{asked: f.Asked, closeStatement: f.CloseStatement}
}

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

var ServerCaptureCloseViewForTest = func(s *core.Server, ctx apicontext.Context, q core.Queryer, key string, read *checkkit.CloseCheckRead, queries apidelivery.CloseFactQueries) (*closeView, error) {
	return Of(s).captureCloseView(ctx, q, key, read, queries)
}

var ServerCloseRunOfForTest = func(s *core.Server, ctx apicontext.Context, reader *checkkit.ComparisonReader) (*checkkit.CloseRun, error) {
	return Of(s).closeRunOf(ctx, reader)
}

var ServerDecideFromStorageForTest = func(s *core.Server, ctx apicontext.Context, key string, read *checkkit.CloseCheckRead, view *closeView, proposed bool, remote *checkkit.CloseRemote, requested *checkkit.CloseRequested) (checkkit.StoredDecision, error) {
	return Of(s).decideFromStorage(ctx, key, read, view, proposed, remote, requested)
}

var ServerFillCloseMissesForTest = func(s *core.Server, ctx apicontext.Context, key string, read *checkkit.CloseCheckRead, misses checkkit.CloseMisses) (bool, bool, bool, error) {
	return Of(s).fillCloseMisses(ctx, key, read, misses)
}

var ServerPrepareCloseRunForTest = func(s *core.Server, ctx apicontext.Context, q core.Queryer, key string, read *checkkit.CloseCheckRead) error {
	return Of(s).prepareCloseRun(ctx, q, key, read)
}

var ServerRunCloseChecksForTest = func(s *core.Server, ctx apicontext.Context, pool *store.Pool, key string, read *checkkit.CloseCheckRead, reader *checkkit.ComparisonReader, checks []apidisplaymodel.CheckBlock) (error, error) {
	return Of(s).runCloseChecks(ctx, pool, key, read, reader, checks)
}

const StatusChangeRuleSentenceForTest = StatusChangeRuleSentence

var StopCauseOfForTest = stopCauseOf

var WriteIssueComponentsForTest = writeIssueComponents

func VerifiedCloseDeploysForTest(read *VerifiedCloseCheckRead, repo string) core.CloseDeploySampleForTest {
	return checkkit.CloseDeploysForTest(read.Close, repo)
}

func VerifiedCloseReadsExactBranchesForTest(read *VerifiedCloseCheckRead) bool {
	return read.readsExactBranches()
}

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
