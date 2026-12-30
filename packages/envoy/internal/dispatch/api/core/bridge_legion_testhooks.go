//go:build testhooks

package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// What the tests of legion alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var AdmitsDelegationForTest = AdmitsDelegation

var ApplyDelegationPolicyForTest = ApplyDelegationPolicy

var ArtifactMetadataForTest = ArtifactMetadata

type CheckStateCIFieldsForTest struct {
	Ci     *model.CheckCI
	Result *displaymodel.CheckResult
}

type CheckStateSubjectFieldsForTest struct {
	Head         string
	PullRequests []checkStatePullRequest
	Repo         string
}

var CurrentTaskArchitectForTest = CurrentTaskArchitect

const DelegationIssueCommentForTest = DelegationIssueCommentForAPI

func DeliveryHubNoteChannelForTest(v *deliveryHubNote) string { return v.channel }

func DeliveryHubNotePayloadForTest(v *deliveryHubNote) string { return v.payload }

func DeliveryLiveClassesReadsOfForTest(v deliveryLiveClasses) viewReads { return v.reads }

func DeliveryLiveSpecIssueForTest(v *deliveryLiveSpec) string { return v.issue }

func DeliverySubscriptionReaderEpochForTest(v *DeliverySubscription) *<-chan struct{} {
	return &v.ReaderEpoch
}

func DeliveryViewSpecForTest(v *deliveryView) deliveryLiveSpec { return v.spec }

const KindComputationForTest = KindComputationForAPI

var LoadMessageDeliveryAttemptForTest = LoadMessageDeliveryAttempt

func NewCheckStateCIForTest(f CheckStateCIFieldsForTest) *CheckStateCI {
	return &CheckStateCI{Ci: f.Ci, Result: f.Result}
}

func NewCheckStateSubjectForTest(f CheckStateSubjectFieldsForTest) *CheckStateSubject {
	return &CheckStateSubject{Head: f.Head, PullRequests: f.PullRequests, Repo: f.Repo}
}

var ReadTaskPlanHolderForTest = ReadTaskPlanHolder

const ReportSessionRefusalForTest = reportSessionRefusal

var TaskDependencyContextForTest = TaskDependencyContext

const TelemetryNotConfiguredForTest = telemetryNotConfigured

const ViewMaxWaitForTest = viewMaxWait

const ViewReadsLegionForTest = viewReadsLegion

var VisibleArtifactAttributionForTest = VisibleArtifactAttribution

const RaiseOutcomeRefusedForTest = raiseOutcomeRefused

// What the tests of legion alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func TaskNoticeMessageBodyForTest(v *TaskNoticeMessage) string { return v.Body }

func TaskNoticeMessageSessionForTest(v *TaskNoticeMessage) string { return v.Session }

var TaskReportDecisionForTest = TaskReportDecision
