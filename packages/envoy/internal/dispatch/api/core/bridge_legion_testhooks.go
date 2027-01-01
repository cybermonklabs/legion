//go:build testhooks

package core

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// What the tests of legion alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var AdmitsDelegationForTest = AdmitsDelegation

var ArtifactMetadataForTest = ArtifactMetadata

type CheckStateCIFieldsForTest struct {
	Ci     *model.CheckCI
	Result *displaymodel.CheckResult
}

var CurrentTaskArchitectForTest = CurrentTaskArchitect

func DeliveryHubNoteChannelForTest(v *deliveryHubNote) string { return v.channel }

func DeliveryHubNotePayloadForTest(v *deliveryHubNote) string { return v.payload }

func DeliveryLiveSpecIssueForTest(v *deliveryLiveSpec) string { return v.issue }

func DeliverySubscriptionReaderEpochForTest(v *DeliverySubscription) *<-chan struct{} {
	return &v.ReaderEpoch
}

type GoingMutationKeyForTest = GoingMutationKey

var ReadTaskPlanHolderForTest = ReadTaskPlanHolder

const ReportSessionRefusalForTest = reportSessionRefusal

const TelemetryNotConfiguredForTest = telemetryNotConfigured

const ViewMaxWaitForTest = viewMaxWait

var VisibleArtifactAttributionForTest = VisibleArtifactAttribution

const RaiseOutcomeInputForTest = raiseOutcomeInput

const RaiseOutcomeRefusedForTest = raiseOutcomeRefused

// What the tests of legion alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
