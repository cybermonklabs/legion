//go:build testhooks

package core

import (
	"context"

	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// What the tests of delivery alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func DeliveryHubCatchUpNowFuncForTest(v *DeliveryHub) func() { return v.catchUpNow }

var DeliveryHubEventPageForTest = (*DeliveryHub).eventPage

func DeliveryHubLifetimeForTest(v *DeliveryHub) context.Context { return v.Lifetime }

func DeliveryHubNoteThroughForTest(v *deliveryHubNote) int64 { return v.through }

func DeliveryHubRunningForTest(v *DeliveryHub) *duty.Work { return &v.Running }

type DeliveryLiveConnForTest = deliveryLiveConn

func DeliveryLiveEncodedRevsForTest(v *deliveryLiveEncoded) DeliveryLiveRevs { return v.revs }

var DeliveryLiveEncodedSnapshotForTest = deliveryLiveEncoded.snapshot

type DeliveryLiveSpecForTest = deliveryLiveSpec

type DeliveryViewFieldsForTest struct {
	Issues map[string]struct{}
	Spec   deliveryLiveSpec
}

func DeliveryViewIssuesForTest(v *deliveryView) map[string]struct{} { return v.issues }

var DeliveryViewTouchedByForTest = (*deliveryView).touchedBy

var DeployRecorderRowsAllowsForTest = DeployRecorderRows.allows

var DiffDeliveryBodyForTest = diffDeliveryBody

type HubEventLogForTest = hubEventLog

func HubEventLogPositionForTest(v *hubEventLog) *int64 { return &v.position }

func HubEventLogTakenForTest(v *hubEventLog) *events.Taken { return &v.taken }

func HubGenerationEpochForTest(v *hubGeneration) int64 { return v.epoch }

func HubGenerationReadyForTest(v *hubGeneration) chan struct{} { return v.ready }

func HubGenerationWakeWorkForTest(v *hubGeneration) chan struct{} { return v.wakeWork }

type HubHeardForTest = hubHeard

type HubInboxFieldsForTest struct {
	Filled chan struct{}
}

var HubInboxRetryForTest = (*hubInbox).retry

var HubInboxTakeForTest = (*hubInbox).take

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

func NewDeliveryViewForTest(f DeliveryViewFieldsForTest) *deliveryView {
	return &deliveryView{issues: f.Issues, spec: f.Spec}
}

func NewHubInboxForTest(f HubInboxFieldsForTest) *hubInbox { return &hubInbox{filled: f.Filled} }

func NewLegionBoardPopulationForTest(f LegionBoardPopulationFieldsForTest) *legionBoardPopulation {
	return &legionBoardPopulation{cards: f.Cards, project: f.Project, telemetry: f.Telemetry}
}

var ProvesServiceAloneForTest = provesServiceAlone

func RuleCallerActorForTest(v *RuleCaller) model.Actor { return v.Actor }

func RuleCallerBrokerForTest(v *RuleCaller) bool { return v.Broker }

type UndeliveredDocumentFieldsForTest struct {
	Id       *string
	IssueKey *string
	Kind     string
	Primary  bool
	Project  string
	Slug     string
}

// What the tests of delivery alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func SweepCutoffAtForTest(v *SweepCutoff) time.Time { return v.At }

func SweepCutoffClockOfForTest(v SweepCutoff) clock.Clock { return v.Clock }

type SweepCutoffForTest = SweepCutoff

var SweepCutoffFromForTest = SweepCutoffFrom

type SweepCutoffKeyForTest = SweepCutoffKey
