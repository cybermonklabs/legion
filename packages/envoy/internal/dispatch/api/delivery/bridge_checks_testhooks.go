//go:build testhooks

package delivery

import (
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

var AwaitsManualResultsForTest = awaitsManualResults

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

const DeployFingerprintMaxForTest = deployFingerprintMax

var DeployImageDigestForTest = deployImageDigest

var DeployProgramForTest = deployProgram

var ErrEvidenceOwnersChangedForTest = errEvidenceOwnersChanged

const GateReadAtHeadForTest = gateReadAtHead

var GateReaderAcceptanceAtForTest = (*GateReader).acceptanceAt

func GateReaderFaultsForTest(v *GateReader) *map[string]error { return &v.testHooks.faults }

var GateReaderResultsOfChecksForTest = (*GateReader).resultsOfChecks

var GateReaderStoredGateHeadForTest = (*GateReader).storedGateHead

func GateReaderWorkerForTest(v *GateReader) **conflicts.Client { return &v.worker }

var GateResultsOfForTest = gateResultsOf

var HoldsCheckStatesToPublishForTest = holdsCheckStatesToPublish

const MaxEvidenceLockRoundsForTest = maxEvidenceLockRounds

func NewCheckStatePRRowForTest(f CheckStatePRRowFieldsForTest) *checkStatePRRow {
	return &checkStatePRRow{number: f.Number, repo: f.Repo}
}

func NewCheckStatesSettlerForTest2(f CheckStatesSettlerFieldsForTest) *checkStatesSettler {
	return &checkStatesSettler{ciRecords: f.CiRecords, dispatch: f.Dispatch, docs: f.Docs, evidence: f.Evidence, heads: f.Heads, pool: f.Pool, stagedCI: f.StagedCI,
		workflowContext: core.Deps{}.WorkflowContext}
}

func NewPrExpiryForTest(f PrExpiryFieldsForTest) *prExpiry {
	return &prExpiry{earliest: f.Earliest, isFormer: f.IsFormer, latest: f.Latest, multiKey: f.MultiKey}
}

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

var RefusedIssuesHoldsForTest = (*refusedIssues).holds

func RestartOnNewOwnersForTest[T any](round func() (T, error)) (T, error) {
	return restartOnNewOwners[T](round)
}

var SameStringSetForTest = sameStringSet

func TaskGateResultAcceptedForTest(v *taskGateResult) bool { return v.accepted }

func TaskGateResultEvidenceHeadForTest(v *taskGateResult) string { return v.evidenceHead }

func TaskGateResultFailingForTest(v *taskGateResult) []string { return v.failing }

func TaskGateResultMissingForTest(v *taskGateResult) []workflowstore.MissingEvidence {
	return v.missing
}

var TaskGateResultOfForTest = taskGateResultOf

var ValidDeployFingerprintForTest = validDeployFingerprint

var ValidDeployGenerationForTest = validDeployGeneration

var WithoutNewestFailuresForTest = withoutNewestFailures
