//go:build testhooks

package streamkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/events"
)

// What the tests of delivery alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func DeliveryHubNoteThroughForTest(v *DeliveryHubNote) int64 { return v.Through }

type DeliveryLiveConnForTest = DeliveryLiveConn

func DeliveryLiveEncodedRevsForTest(v *DeliveryLiveEncoded) DeliveryLiveRevs { return v.Revs }

var DeliveryLiveEncodedSnapshotForTest = DeliveryLiveEncoded.Snapshot

var DiffDeliveryBodyForTest = DiffDeliveryBody

type HubEventLogForTest = HubEventLog

func HubEventLogPositionForTest(v *HubEventLog) *int64 { return &v.Position }

func HubEventLogTakenForTest(v *HubEventLog) *events.Taken { return &v.Taken }

type HubHeardForTest = HubHeard

type HubInboxFieldsForTest struct {
	Filled chan struct{}
}

var HubInboxRetryEventsForTest = (*HubInbox).RetryEvents

var HubInboxTakeForTest = (*HubInbox).Take

type LegionBoardColumnForTest = legionBoardColumn

var LegionBoardColumnLabelsForTest = legionBoardColumnLabels

var LegionBoardComputeForTest = LegionBoardCompute

type LegionBoardHeaderForTest = legionBoardHeader

type LegionBoardPopulationFieldsForTest struct {
	Cards     map[string][]legionBoardCard
	Project   string
	Telemetry legionBoardTelemetry
}

type LegionBoardWaitingForTest = legionBoardWaiting

var LiveHeartbeatForTest = liveHeartbeat

func NewHubInboxForTest(f HubInboxFieldsForTest) *HubInbox { return &HubInbox{Filled: f.Filled} }

func NewLegionBoardPopulationForTest(f LegionBoardPopulationFieldsForTest) *LegionBoardPopulation {
	return &LegionBoardPopulation{Cards: f.Cards, Project: f.Project, telemetry: f.Telemetry}
}
