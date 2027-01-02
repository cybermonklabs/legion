//go:build testhooks

package streamkit

import (
	"context"
	"encoding/json"
	"sync"

	"github.com/sjawhar/envoy/dispatchwire"
)

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const DeliveryCauseChangeForTest = DeliveryCauseChange

func DeliveryHubNoteCauseForTest(v *DeliveryHubNote) string { return v.Cause }

func DeliveryHubNoteEventIDForTest(v *DeliveryHubNote) int64 { return v.EventID }

type DeliveryHubNoteForTest = DeliveryHubNote

func DeliveryHubNoteViewForTest(v *DeliveryHubNote) string { return v.View }

func DeliveryHubNoteWhatForTest(v *DeliveryHubNote) string { return v.What }

func DeliveryLiveEncodedBodyForTest(v *DeliveryLiveEncoded) json.RawMessage { return v.Body }

type DeliveryLiveEncodedForTest = DeliveryLiveEncoded

func DeliveryLiveEncodedKindForTest(v *DeliveryLiveEncoded) string { return v.Kind }

type DeliverySubscriptionForTest = DeliverySubscription

var EncodeLiveEventForTest = EncodeLiveEvent

var EventDisplayTreesForTest = eventDisplayTrees

func HubHeardConnectedForTest(v *HubHeard) bool { return v.Connected }

func HubHeardEventsForTest(v *HubHeard) bool { return v.Events }

func HubInboxHeardForTest(v *HubInbox) *HubHeard { return &v.heard }

func HubInboxMuForTest(v *HubInbox) *sync.Mutex { return &v.mu }

type HubTimerForTest = HubTimer

type LegionBoardCardForTest = legionBoardCard

type LegionBoardResponseForTest = LegionBoardResponse

const LegionBoardTelemetryDaysForTest = legionBoardTelemetryDays

type LegionBoardTelemetryForTest = legionBoardTelemetry

const LegionBoardViewForTest = LegionBoardView

type LegionIssueReadForTest = LegionIssueRead

const LegionIssueViewForTest = LegionIssueView

type LiveKindFieldsForTest struct {
	Resumes bool
	Start   func(ctx context.Context, stream LiveStreamer, sub string, view LiveView, resume *EventsLiveResume) (LiveSubscription, *dispatchwire.LiveError)
}

type LiveKindForTest = LiveKind

func LiveSocketCtxForTest(v *LiveSocket) context.Context { return v.Ctx }

type LiveSocketForTest = LiveSocket

func LiveSocketQueueForTest(v *LiveSocket) chan any { return v.Queue }

var LiveSocketSetAllForTest = (*LiveSocketSet).All

func LiveSocketStreamForTest(v *LiveSocket) *chan LiveStreamFrame { return &v.Stream }

type LiveStreamerForTest = LiveStreamer

type LiveSubscriptionForTest = LiveSubscription

type LiveSubscriptionStreamFieldsForTest struct {
	Socket *LiveSocket
}

var NatsExitWaitArmForTest = (*NatsExitWait).Arm

func NewLiveKindForTest(f LiveKindFieldsForTest) *LiveKind {
	return &LiveKind{Resumes: f.Resumes, Start: f.Start}
}

func NewLiveSubscriptionStreamForTest(f LiveSubscriptionStreamFieldsForTest) *LiveSubscriptionStream {
	return &LiveSubscriptionStream{Socket: f.Socket}
}

type QueuedLiveEventForTest = QueuedLiveEvent

func QueuedLiveEventWireForTest(v *QueuedLiveEvent) LiveEventFrame { return v.Wire }

const TelemetryConfiguredForTest = telemetryConfigured

const ViewQuietForTest = ViewQuiet
