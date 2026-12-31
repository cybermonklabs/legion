//go:build testhooks

package api

import (
	"context"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"

	"github.com/sjawhar/envoy/internal/dispatch/store"

	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// What the tests of checks alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type CheckResultDryRunForTest = checkResultDryRun

var CheckResultLineForTest = checkResultLine

func CheckStateAtDeferredForTest(v *checkStateAt) bool { return v.deferred }

func CheckStateAtFailedCIRunIDsForTest(v *checkStateAt) []int64 { return v.failedCIRunIDs }

type CheckStatePRRowFieldsForTest struct {
	Number int
	Repo   string
}

type CheckStatePRRowForTest = checkStatePRRow

var CheckStatesCIAtForTest = checkStatesCIAt

const CheckStatesLeasePrefixForTest = checkStatesLeasePrefix

var CheckStatesListenerCIAtForTest = checkStatesListenerCIAt

func CheckStatesSettlerDispatchForTest(v *checkStatesSettler) cievents.DispatchChecks {
	return v.dispatch
}

func CheckStatesSettlerDocsForTest(v *checkStatesSettler) *docs.API { return &v.docs }

func CheckStatesSettlerEvidenceForTest(v *checkStatesSettler) *cievents.Reader { return &v.evidence }

type CheckStatesSettlerFieldsForTest struct {
	CiRecords delivery.CIRecords
	Dispatch  cievents.DispatchChecks
	Docs      docs.API
	Evidence  cievents.Reader
	Heads     *delivery.Attributor
	Pool      *store.Pool
	StagedCI  bool
}

func CheckStatesSettlerHeadsForTest(v *checkStatesSettler) *delivery.Attributor { return v.heads }

func CheckStatesSettlerLeasesForTest(v *checkStatesSettler) duty.Leases { return v.leases }

var CheckStatesSettlerOwedIssuesForTest = (*checkStatesSettler).owedIssues

func CheckStatesSettlerPoolForTest(v *checkStatesSettler) *store.Pool { return v.pool }

var CheckStatesSettlerReadBacklogForTest = (*checkStatesSettler).readBacklog

func CheckStatesSettlerRefusedForTest(v *checkStatesSettler) *refusedIssues { return &v.refused }

var CheckStatesSettlerRetryAfterForTest = (*checkStatesSettler).retryAfter

func CheckStatesSettlerScheduleForTest(v *checkStatesSettler) *core.CheckStatesSchedule {
	return &v.schedule
}

const CiCaseFailureForTest = ciCaseFailure

func CiExpiryByPRForTest(v *ciExpiry) map[checkStatePRRow]prExpiry { return v.byPR }

var CiReadSettlesForTest = ciReadSettles

type CiWholeReadsForTest = ciWholeReads

func CiWholeReadsAskForTest(v *CiWholeReadsForTest) []CheckStatePRRowForTest { return v.ask }

func CiWholeReadsClearsForTest(v *CiWholeReadsForTest, row CheckStatePRRowForTest) bool {
	for _, answer := range v.clear {
		if answer.checkStatePRRow == row {
			return true
		}
	}
	return false
}

var CompatibilityCurrencyForTest = compatibilityCurrency

const DeployFingerprintMaxForTest = deployFingerprintMax

var DeployImageDigestForTest = deployImageDigest

var DeployProgramForTest = deployProgram

var ErrEvidenceOwnersChangedForTest = errEvidenceOwnersChanged

const GateReadAtHeadForTest = gateReadAtHead

var GateReaderAcceptanceAtForTest = (*GateReader).acceptanceAt

func GateReaderFaultsForTest(v *GateReader) *map[string]error { return &v.faults }

var GateReaderStoredGateHeadForTest = (*GateReader).storedGateHead

func GateReaderWorkerForTest(v *GateReader) **conflicts.Client { return &v.worker }

var GateResultsOfForTest = gateResultsOf

var HoldsCheckStatesToPublishForTest = holdsCheckStatesToPublish

type IssueChecksV2ForTest = issueChecksV2

const LinkedPullRequestReadsForTest = linkedPullRequestReads

const MaxEvidenceLockRoundsForTest = maxEvidenceLockRounds

const MaxSourceMapReadsForTest = maxSourceMapReads

func NewCheckStatePRRowForTest(f CheckStatePRRowFieldsForTest) *checkStatePRRow {
	return &checkStatePRRow{number: f.Number, repo: f.Repo}
}

func NewCheckStatesSettlerForTest2(f CheckStatesSettlerFieldsForTest) *checkStatesSettler {
	return &checkStatesSettler{ciRecords: f.CiRecords, dispatch: f.Dispatch, docs: f.Docs, evidence: f.Evidence, heads: f.Heads, pool: f.Pool, stagedCI: f.StagedCI}
}

var NewComparisonReaderForTest = func(apiMoveServer *server, arg0 string, arg1 bool, arg2 map[string]core.RepositoryAnswer) *core.ComparisonReader {
	return core.NewComparisonReader(func() *core.Server {
		if apiMoveServer == nil {
			return nil
		}
		return apiMoveServer.Server
	}(), arg0, arg1, arg2)
}

func NewPrExpiryForTest(f PrExpiryFieldsForTest) *prExpiry {
	return &prExpiry{earliest: f.Earliest, isFormer: f.IsFormer, latest: f.Latest, multiKey: f.MultiKey}
}

func NewResolvedCheckForTest(f ResolvedCheckFieldsForTest) *resolvedCheck {
	return &resolvedCheck{checkBlockRef: f.CheckBlockRef}
}

var OpenAPIObjectFieldsForTest = openAPIObjectFields

var OpenAPIOmitsEmptyForTest = openAPIOmitsEmpty

var PlacedDerivedForTest = placedDerived

func PrExpiryEarliestForTest(v *prExpiry) time.Time { return v.earliest }

type PrExpiryFieldsForTest struct {
	Earliest time.Time
	IsFormer bool
	Latest   time.Time
	MultiKey bool
}

type PrExpiryForTest = prExpiry

func PrExpiryIsFormerForTest(v *prExpiry) bool { return v.isFormer }

func PrExpiryLatestForTest(v *prExpiry) time.Time { return v.latest }

func PrExpiryMultiKeyForTest(v *prExpiry) bool { return v.multiKey }

const ReasonNoPullRequestForTest = reasonNoPullRequest

const ReasonNoRepositoryForTest = reasonNoRepository

var RefusedIssuesHoldsForTest = (*refusedIssues).holds

type ResolvedCheckFieldsForTest struct {
	CheckBlockRef checkBlockRef
}

func RestartOnNewOwnersForTest[T any](round func() (T, error)) (T, error) {
	return restartOnNewOwners[T](round)
}

const ResultRolesNamedMetricForTest = resultRolesNamedMetric

var SameStringSetForTest = sameStringSet

var ServerBranchWriteForTest = (*server).BranchWrite

func ServerBranchesForTest(v *server) *delivery.Branches { return &v.Branches }

func ServerCheckStatesHooksForTest(v *server) *core.CheckStatesHooks { return &v.CheckStatesHooks }

func ServerCheckStatesScheduleForTest(v *server) *core.CheckStatesSchedule {
	return &v.CheckStatesSchedule
}

var ServerCiReadBoundForTest = (*server).CiReadBound

var ServerDeriveCIResultsForTest = (*server).DeriveCIResults

var ServerReadCIRunsForTest = (*server).ReadCIRuns

func ServerRecordSpecCheckResultFuncForTest(v *server) func(w http.ResponseWriter, r *http.Request) {
	return v.recordSpecCheckResult
}

func ServerResultsClaimedForTest(v *server) *func(ctx context.Context, repo string, sha string) {
	return &v.ResultsClaimed
}

func ServerResultsClaimingForTest(v *server) *func(ctx context.Context, repo string, sha string) {
	return &v.ResultsClaiming
}

func ServerResultsClockForTest(v *server) *func() time.Time { return &v.ResultsClock }

var ServerResultsNowForTest = (*server).ResultsNow

func ServerResultsReadingThroughForTest(v *server) *func(ctx context.Context, repo string, sha string) {
	return &v.ResultsReadingThrough
}

func ServerResultsStoredForTest(v *server) *func(ctx context.Context, repo string, sha string) {
	return &v.ResultsStored
}

var ServerRunCheckStatesForTest = (*server).runCheckStates

func ServerStoredHeadsReadContextForTest(v *server) *func(ctx context.Context, repo string, sha string) context.Context {
	return &v.StoredHeadsReadContext
}

const SourceMapReadWaitForTest = sourceMapReadWait

const SourceMapStoreReadTimeoutForTest = sourceMapStoreReadTimeout

type SpecCheckResultInputForTest = specCheckResultInput

func TaskGateResultAcceptedForTest(v *taskGateResult) bool { return v.accepted }

func TaskGateResultEvidenceHeadForTest(v *taskGateResult) string { return v.evidenceHead }

func TaskGateResultFailingForTest(v *taskGateResult) []string { return v.failing }

func TaskGateResultMissingForTest(v *taskGateResult) []workflowstore.MissingEvidence {
	return v.missing
}

var TaskGateResultOfForTest = taskGateResultOf

var ValidDeployFingerprintForTest = validDeployFingerprint

var ValidDeployGenerationForTest = validDeployGeneration

var ValidSpecCheckResultInputForTest = validSpecCheckResultInput

var WithoutNewestFailuresForTest = withoutNewestFailures
