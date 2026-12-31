//go:build testhooks

package api

import (
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"

	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// What the tests of legion alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type AgentPodRowForTest = agentPodRow

const AgentStateCutoffSkewForTest = agentStateCutoffSkew

type ApprovalRequestResponseForTest = approvalRequestResponse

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

var DelegationBodyRefusalForTest = delegationBodyRefusal

var GateReaderOrdinaryTaskHeadForTest = (*GateReader).ordinaryTaskHead

var GateReaderReturnTaskHeadForTest = (*GateReader).returnTaskHead

var GateReaderReturnUncarriedTaskHeadsForTest = (*GateReader).returnUncarriedTaskHeads

var GateReaderSettleJoinedTaskMergesForTest = (*GateReader).settleJoinedTaskMerges

func HeadStatesPullChecksForTest(v *headStates) *[]workflowstore.PullCheckScope { return &v.pullChecks }

var IsReportAcceptanceKeyForTest = isReportAcceptanceKey

var IsReportRefusalKeyForTest = isReportRefusalKey

type IssueDesignGateInputForTest = issueDesignGateInput

type IssueWorkflowReadForTest = issueWorkflowRead

type LegionAdmissionBlocksResponseForTest = legionAdmissionBlocksResponse

type LegionObservationItemForTest = legionObservationItem

const LegionObservationsBatchForTest = legionObservationsBatch

func NewCheckStateKeyForTest(f CheckStateKeyFieldsForTest) *checkStateKey {
	return &checkStateKey{check: f.Check, head: f.Head, repo: f.Repo}
}

func NewSlowWriteArmForTest(f SlowWriteArmFieldsForTest) *slowWriteArm {
	return &slowWriteArm{delay: f.Delay, released: f.Released}
}

type ParentApprovalResponseForTest = parentApprovalResponse

const PodSeriesUnavailableForTest = podSeriesUnavailable

type PreparedPullCheckResultForTest = preparedPullCheckResult

var ServerPublishForTest = (*server).Publish

var ServerQueueApprovalReviewsForTest = (*server).QueueApprovalReviews

var ServerReadLegionBoardForTest = (*server).ReadLegionBoard

func ServerSlowWritesForTest(v *server) *sync.Map { return &v.Hooks.SlowWrites }

type SlowWriteArmFieldsForTest struct {
	Delay    time.Duration
	Released chan struct{}
}

var StateAtSubjectForTest = stateAtSubject

func TaskNoticeMessageBodyForTest(v *taskNoticeMessage) string { return v.body }

func TaskNoticeMessageSessionForTest(v *taskNoticeMessage) string { return v.session }

var TaskReportDecisionForTest = taskReportDecision

var UncarriedTaskProducerForTest = uncarriedTaskProducer

var UpsertCheckStateForTest = upsertCheckState

var AnswerLegionFenceForTest = answerLegionFence

const FenceCheckTransactionForTest = fenceCheckTransaction

type LegionFenceAnswerForTest = legionFenceAnswer

const LegionFenceChecksMetricForTest = legionFenceChecksMetric

const LegionFenceRaisesMetricForTest = legionFenceRaisesMetric

const LegionFenceRefusedMessageForTest = legionFenceRefusedMessage

var ParseLegionEpochForTest = parseLegionEpoch

const RaiseOutcomeBusyForTest = raiseOutcomeBusy

const RaiseOutcomeInputForTest = raiseOutcomeInput

const RaiseOutcomeNotCheckedForTest = raiseOutcomeNotChecked

const RaiseOutcomeRaisedForTest = raiseOutcomeRaised

const RaiseOutcomeUnchangedForTest = raiseOutcomeUnchanged

var ServerRouteLayersForTest = (*server).routeLayers
