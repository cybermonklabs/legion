//go:build testhooks

package api

import (
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// What the tests of legion alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var AdmitsDelegationForTest = admitsDelegation

type AgentPodRowForTest = agentPodRow

const AgentStateCutoffSkewForTest = agentStateCutoffSkew

var ApplyDelegationPolicyForTest = applyDelegationPolicy

type ApprovalRequestResponseForTest = approvalRequestResponse

var ArtifactMetadataForTest = artifactMetadata

func CheckStateAtVersionForTest(v *checkStateAt) *int { return &v.version }

type CheckStateCIFieldsForTest struct {
	Ci     *model.CheckCI
	Result *displaymodel.CheckResult
}

type CheckStateKeyFieldsForTest struct {
	Check string
	Head  string
	Repo  string
}

type CheckStateSubjectFieldsForTest struct {
	Head         string
	PullRequests []checkStatePullRequest
	Repo         string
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

var CurrentTaskArchitectForTest = currentTaskArchitect

func DeliveryHubNoteChannelForTest(v *deliveryHubNote) string { return v.channel }

func DeliveryHubNotePayloadForTest(v *deliveryHubNote) string { return v.payload }

var DeliveryHubReadLegionBoardViewForTest = (*deliveryHub).readLegionBoardView

func DeliveryLiveClassesReadsOfForTest(v deliveryLiveClasses) viewReads { return v.reads }

func DeliveryLiveSpecIssueForTest(v *deliveryLiveSpec) string { return v.issue }

func DeliverySubscriptionReaderEpochForTest(v *deliverySubscription) *<-chan struct{} {
	return &v.readerEpoch
}

func DeliveryViewReadViewerForTest(v *deliveryViewRead) *model.Viewer { return v.viewer }

func DeliveryViewSpecForTest(v *deliveryView) deliveryLiveSpec { return v.spec }

var GateReaderOrdinaryTaskHeadForTest = (*GateReader).ordinaryTaskHead

var GateReaderReturnTaskHeadForTest = (*GateReader).returnTaskHead

var GateReaderReturnUncarriedTaskHeadsForTest = (*GateReader).returnUncarriedTaskHeads

var GateReaderSettleJoinedTaskMergesForTest = (*GateReader).settleJoinedTaskMerges

func HeadStatesPullChecksForTest(v *headStates) *[]workflowstore.PullCheckScope { return &v.pullChecks }

var IsReportAcceptanceKeyForTest = isReportAcceptanceKey

var IsReportRefusalKeyForTest = isReportRefusalKey

type LegionAdmissionBlocksResponseForTest = legionAdmissionBlocksResponse

type LegionObservationItemForTest = legionObservationItem

const LegionObservationsBatchForTest = legionObservationsBatch

func NewCheckStateCIForTest(f CheckStateCIFieldsForTest) *checkStateCI {
	return &checkStateCI{ci: f.Ci, result: f.Result}
}

func NewCheckStateKeyForTest(f CheckStateKeyFieldsForTest) *checkStateKey {
	return &checkStateKey{check: f.Check, head: f.Head, repo: f.Repo}
}

func NewCheckStateSubjectForTest(f CheckStateSubjectFieldsForTest) *checkStateSubject {
	return &checkStateSubject{head: f.Head, pullRequests: f.PullRequests, repo: f.Repo}
}

func NewSlowWriteArmForTest(f SlowWriteArmFieldsForTest) *slowWriteArm {
	return &slowWriteArm{delay: f.Delay, released: f.Released}
}

type ParentApprovalResponseForTest = parentApprovalResponse

type PreparedPullCheckResultForTest = preparedPullCheckResult

var ReadTaskPlanHolderForTest = readTaskPlanHolder

const ReportSessionRefusalForTest = reportSessionRefusal

var ServerPublishForTest = (*server).publish

var ServerQueueApprovalReviewsForTest = (*server).queueApprovalReviews

var ServerReadLegionBoardForTest = (*server).readLegionBoard

func ServerSlowWritesForTest(v *server) *sync.Map { return &v.slowWrites }

type SlowWriteArmFieldsForTest struct {
	Delay    time.Duration
	Released chan struct{}
}

var SocketReaderContextForTest = socketReaderContext

var StateAtSubjectForTest = stateAtSubject

var TaskDependencyContextForTest = taskDependencyContext

func TaskNoticeMessageBodyForTest(v *taskNoticeMessage) string { return v.body }

func TaskNoticeMessageSessionForTest(v *taskNoticeMessage) string { return v.session }

var TaskReportDecisionForTest = taskReportDecision

const TelemetryNotConfiguredForTest = telemetryNotConfigured

var UncarriedTaskProducerForTest = uncarriedTaskProducer

var UpsertCheckStateForTest = upsertCheckState

const ViewMaxWaitForTest = viewMaxWait

const ViewReadsLegionForTest = viewReadsLegion

var VisibleArtifactAttributionForTest = visibleArtifactAttribution
