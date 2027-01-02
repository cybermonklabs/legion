//go:build testhooks

package delivery

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/checkapply"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// What the tests of legion alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func CheckStateAtVersionForTest(v *checkStateAt) *int { return &v.version }

type CheckStateKeyFieldsForTest struct {
	Check string
	Head  string
	Repo  string
}

func CheckStatesComputedArtifactForTest(v *checkStatesComputed) *string { return v.artifact }

func CheckStatesComputedBasisOwedForTest(v *checkStatesComputed) **string { return &v.basisOwed }

func CheckStatesComputedExpiresAtForTest(v *checkStatesComputed) time.Time { return v.expiresAt }

type CheckStatesComputedForTest = checkStatesComputed

func CheckStatesComputedPullScopeOwedForTest(v *checkStatesComputed) *[]string {
	return &v.pullScopeOwed
}

func CheckStatesComputedRetryForTest(v *checkStatesComputed) bool { return v.retry }

func CheckStatesSettlerEventsForTest(v *checkStatesSettler) *events.Broker { return v.events }

func CheckStatesSettlerTaskGateForTest(v *checkStatesSettler) **GateReader { return &v.taskGate }

var GateReaderConfirmJoinedApprovalForTest = (*GateReader).confirmJoinedApproval

var GateReaderOrdinaryTaskHeadForTest = (*GateReader).ordinaryTaskHead

var GateReaderRecordLandedTaskCarryForTest = (*GateReader).recordLandedTaskCarry

var GateReaderReturnTaskHeadForTest = (*GateReader).returnTaskHead

var GateReaderReturnUncarriedTaskHeadsForTest = (*GateReader).returnUncarriedTaskHeads

var GateReaderSettleJoinedTaskMergesForTest = (*GateReader).settleJoinedTaskMerges

var GateReaderSettleMergedJoinedInputsForTest = (*GateReader).settleMergedJoinedInputs

var GateReaderTaskMergeEvidenceForTest = (*GateReader).taskMergeEvidence

var GateReaderReadJoinedBaseTipForTest = (*GateReader).readJoinedBaseTip

func HeadStatesPullChecksForTest(v *headStates) *[]workflowstore.PullCheckScope { return &v.pullChecks }

func NewCheckStateKeyForTest(f CheckStateKeyFieldsForTest) *checkStateKey {
	return &checkStateKey{check: f.Check, head: f.Head, repo: f.Repo}
}

var StateAtSubjectForTest = stateAtSubject

var UncarriedTaskProducerForTest = uncarriedTaskProducer

var UpsertCheckStateForTest = upsertCheckState

func TaskGateResultJoinedProofForTest(v *taskGateResult) *workflowstore.JoinedMergeProof {
	return v.joinedProof
}

func TaskGateResultVerificationBasisForTest(v *taskGateResult) *checkapply.VerificationBasis {
	return &v.verificationBasis
}
