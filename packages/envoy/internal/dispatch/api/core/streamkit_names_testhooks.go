//go:build testhooks

package core

import (
	"context"
	"encoding/json"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/streamkit"
	"github.com/sjawhar/envoy/internal/dispatch/events"
)

// These names go when their last user names them in core/streamkit.
type (
	DeliveryHubNoteForTest              = streamkit.DeliveryHubNoteForTest
	DeliveryLiveConnForTest             = streamkit.DeliveryLiveConnForTest
	DeliveryLiveDelta                   = streamkit.DeliveryLiveDelta
	DeliveryLiveEncodedForTest          = streamkit.DeliveryLiveEncodedForTest
	DeliveryLiveSnapshot                = streamkit.DeliveryLiveSnapshot
	DeliverySubscriptionForTest         = streamkit.DeliverySubscriptionForTest
	HubEventLogForTest                  = streamkit.HubEventLogForTest
	HubHeardForTest                     = streamkit.HubHeardForTest
	HubInboxFieldsForTest               = streamkit.HubInboxFieldsForTest
	HubTimerForTest                     = streamkit.HubTimerForTest
	LegionBoardCardForTest              = streamkit.LegionBoardCardForTest
	LegionBoardColumnForTest            = streamkit.LegionBoardColumnForTest
	LegionBoardHeaderForTest            = streamkit.LegionBoardHeaderForTest
	LegionBoardIssueFieldsForTest       = streamkit.LegionBoardIssueFieldsForTest
	LegionBoardPopulationFieldsForTest  = streamkit.LegionBoardPopulationFieldsForTest
	LegionBoardPopulationForTest        = streamkit.LegionBoardPopulationForTest
	LegionBoardResponseForTest          = streamkit.LegionBoardResponseForTest
	LegionBoardTelemetryForTest         = streamkit.LegionBoardTelemetryForTest
	LegionBoardWaitingForTest           = streamkit.LegionBoardWaitingForTest
	LegionIssueReadForTest              = streamkit.LegionIssueReadForTest
	LegionIssueStateForTest             = streamkit.LegionIssueStateForTest
	LegionIssueWaitingLineForTest       = streamkit.LegionIssueWaitingLineForTest
	LegionIssueWaitingOnForTest         = streamkit.LegionIssueWaitingOnForTest
	LiveHeartbeat                       = streamkit.LiveHeartbeat
	LiveKindFieldsForTest               = streamkit.LiveKindFieldsForTest
	LiveKindForTest                     = streamkit.LiveKindForTest
	LiveSocketFieldsForTest             = streamkit.LiveSocketFieldsForTest
	LiveSocketForTest                   = streamkit.LiveSocketForTest
	LiveStreamFrameFieldsForTest        = streamkit.LiveStreamFrameFieldsForTest
	LiveStreamFrameForTest              = streamkit.LiveStreamFrameForTest
	LiveStreamerForTest                 = streamkit.LiveStreamerForTest
	LiveSubscriptionForTest             = streamkit.LiveSubscriptionForTest
	LiveSubscriptionStreamFieldsForTest = streamkit.LiveSubscriptionStreamFieldsForTest
	LiveSubscriptionStreamForTest       = streamkit.LiveSubscriptionStreamForTest
	QueuedLiveEventForTest              = streamkit.QueuedLiveEventForTest
)

const (
	DeliveryCauseChangeForTest               = streamkit.DeliveryCauseChangeForTest
	EventPayloadPrefixForTest                = streamkit.EventPayloadPrefixForTest
	LegionBoardTelemetryDaysForTest          = streamkit.LegionBoardTelemetryDaysForTest
	LegionBoardViewForTest                   = streamkit.LegionBoardViewForTest
	LegionIssueViewForTest                   = streamkit.LegionIssueViewForTest
	LiveSocketCloseWaitForTest               = streamkit.LiveSocketCloseWaitForTest
	LiveSocketCredentialExpiredReasonForTest = streamkit.LiveSocketCredentialExpiredReasonForTest
	LiveSocketQueueForTest2                  = streamkit.LiveSocketQueueForTest2
	LiveSocketWriteWaitForTest               = streamkit.LiveSocketWriteWaitForTest
	TelemetryConfiguredForTest               = streamkit.TelemetryConfiguredForTest
	TelemetryNotConfiguredForTest            = streamkit.TelemetryNotConfiguredForTest
	ViewMaxWaitForTest                       = streamkit.ViewMaxWaitForTest
	ViewQuietForTest                         = streamkit.ViewQuietForTest
	liveSocketMaxAgeReason                   = streamkit.LiveSocketMaxAgeReason
)

var (
	AgentFrameTimingRelayForTest       = streamkit.AgentFrameTimingRelayForTest
	AttachEventTreesForTest            = streamkit.AttachEventTreesForTest
	CardWaitingForTest                 = streamkit.CardWaitingForTest
	DeliveryLiveEncodedSnapshotForTest = streamkit.DeliveryLiveEncodedSnapshotForTest
	DiffDeliveryBodyForTest            = streamkit.DiffDeliveryBodyForTest
	EncodeLiveEventForTest             = streamkit.EncodeLiveEventForTest
	ErrLiveSocketClosedForTest         = streamkit.ErrLiveSocketClosedForTest
	EventDisplayTreesForTest           = streamkit.EventDisplayTreesForTest
	EventPayloadJSONForTest            = streamkit.EventPayloadJSONForTest
	HoldLegionIssueToSightForTest      = streamkit.HoldLegionIssueToSightForTest
	HubInboxRetryEventsForTest         = streamkit.HubInboxRetryEventsForTest
	HubInboxTakeForTest                = streamkit.HubInboxTakeForTest
	LegionBoardColumnLabelsForTest     = streamkit.LegionBoardColumnLabelsForTest
	LegionBoardComputeForTest          = streamkit.LegionBoardComputeForTest
	LegionBoardPopulationCardForTest   = streamkit.LegionBoardPopulationCardForTest
	LegionIssueStateOfForTest          = streamkit.LegionIssueStateOfForTest
	LiveHeartbeatForTest               = streamkit.LiveHeartbeatForTest
	LiveRefusalForTest                 = streamkit.LiveRefusalForTest
	LiveSocketAwaitPongForTest         = streamkit.LiveSocketAwaitPongForTest
	LiveSocketEndedForTest             = streamkit.LiveSocketEndedForTest
	LiveSocketOverflowedForTest        = streamkit.LiveSocketOverflowedForTest
	LiveSocketSetAllForTest            = streamkit.LiveSocketSetAllForTest
	NatsExitWaitArmForTest             = streamkit.NatsExitWaitArmForTest
)

func AgentFrameTimingClosingForTest(v *streamkit.AgentFrameTiming) int {
	return streamkit.AgentFrameTimingClosingForTest(v)
}

func DeliveryHubNoteCauseForTest(v *streamkit.DeliveryHubNote) string {
	return streamkit.DeliveryHubNoteCauseForTest(v)
}

func DeliveryHubNoteChannelForTest(v *streamkit.DeliveryHubNote) string {
	return streamkit.DeliveryHubNoteChannelForTest(v)
}

func DeliveryHubNoteEventIDForTest(v *streamkit.DeliveryHubNote) int64 {
	return streamkit.DeliveryHubNoteEventIDForTest(v)
}

func DeliveryHubNotePayloadForTest(v *streamkit.DeliveryHubNote) string {
	return streamkit.DeliveryHubNotePayloadForTest(v)
}

func DeliveryHubNoteThroughForTest(v *streamkit.DeliveryHubNote) int64 {
	return streamkit.DeliveryHubNoteThroughForTest(v)
}

func DeliveryHubNoteViewForTest(v *streamkit.DeliveryHubNote) string {
	return streamkit.DeliveryHubNoteViewForTest(v)
}

func DeliveryHubNoteWhatForTest(v *streamkit.DeliveryHubNote) string {
	return streamkit.DeliveryHubNoteWhatForTest(v)
}

func DeliveryLiveEncodedBodyForTest(v *streamkit.DeliveryLiveEncoded) json.RawMessage {
	return streamkit.DeliveryLiveEncodedBodyForTest(v)
}

func DeliveryLiveEncodedKindForTest(v *streamkit.DeliveryLiveEncoded) string {
	return streamkit.DeliveryLiveEncodedKindForTest(v)
}

func DeliveryLiveEncodedRevsForTest(v *streamkit.DeliveryLiveEncoded) streamkit.DeliveryLiveRevs {
	return streamkit.DeliveryLiveEncodedRevsForTest(v)
}

func DeliverySubscriptionReaderEpochForTest(v *streamkit.DeliverySubscription) *<-chan struct{} {
	return streamkit.DeliverySubscriptionReaderEpochForTest(v)
}

func HubEventLogPositionForTest(v *streamkit.HubEventLog) *int64 {
	return streamkit.HubEventLogPositionForTest(v)
}

func HubEventLogTakenForTest(v *streamkit.HubEventLog) *events.Taken {
	return streamkit.HubEventLogTakenForTest(v)
}

func HubHeardConnectedForTest(v *streamkit.HubHeard) bool {
	return streamkit.HubHeardConnectedForTest(v)
}

func HubHeardEventsForTest(v *streamkit.HubHeard) bool {
	return streamkit.HubHeardEventsForTest(v)
}

func HubInboxHeardForTest(v *streamkit.HubInbox) *streamkit.HubHeard {
	return streamkit.HubInboxHeardForTest(v)
}

func HubInboxMuForTest(v *streamkit.HubInbox) *sync.Mutex {
	return streamkit.HubInboxMuForTest(v)
}

func LiveSocketCtxForTest(v *streamkit.LiveSocket) context.Context {
	return streamkit.LiveSocketCtxForTest(v)
}

func LiveSocketOverflowedFuncForTest(v *streamkit.LiveSocket) func() bool {
	return streamkit.LiveSocketOverflowedFuncForTest(v)
}

func LiveSocketQueueForTest(v *streamkit.LiveSocket) chan (any) {
	return streamkit.LiveSocketQueueForTest(v)
}

func LiveSocketStopReadDeadlineFuncForTest(v *streamkit.LiveSocket) func() {
	return streamkit.LiveSocketStopReadDeadlineFuncForTest(v)
}

func LiveSocketStreamForTest(v *streamkit.LiveSocket) *chan (streamkit.LiveStreamFrame) {
	return streamkit.LiveSocketStreamForTest(v)
}

func NewHubInboxForTest(f streamkit.HubInboxFieldsForTest) *streamkit.HubInbox {
	return streamkit.NewHubInboxForTest(f)
}

func NewLegionBoardIssueForTest(f streamkit.LegionBoardIssueFieldsForTest) *streamkit.LegionBoardIssue {
	return streamkit.NewLegionBoardIssueForTest(f)
}

func NewLegionBoardPopulationForTest(f streamkit.LegionBoardPopulationFieldsForTest) *streamkit.LegionBoardPopulation {
	return streamkit.NewLegionBoardPopulationForTest(f)
}

func NewLiveKindForTest(f streamkit.LiveKindFieldsForTest) *streamkit.LiveKind {
	return streamkit.NewLiveKindForTest(f)
}

func NewLiveSocketForTest2(f streamkit.LiveSocketFieldsForTest) *streamkit.LiveSocket {
	return streamkit.NewLiveSocketForTest2(f)
}

func NewLiveStreamFrameForTest(f streamkit.LiveStreamFrameFieldsForTest) *streamkit.LiveStreamFrame {
	return streamkit.NewLiveStreamFrameForTest(f)
}

func NewLiveSubscriptionStreamForTest(f streamkit.LiveSubscriptionStreamFieldsForTest) *streamkit.LiveSubscriptionStream {
	return streamkit.NewLiveSubscriptionStreamForTest(f)
}

func QueuedLiveEventWireForTest(v *streamkit.QueuedLiveEvent) streamkit.LiveEventFrame {
	return streamkit.QueuedLiveEventWireForTest(v)
}
