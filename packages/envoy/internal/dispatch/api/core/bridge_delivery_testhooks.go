//go:build testhooks

package core

import (
	"context"

	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/envoy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// What the tests of delivery alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const DeliveryCauseExpiryForTest = deliveryCauseExpiry

var DeliveryColorCountsForTest = deliveryColorCounts

var DeliveryColorFacetsForTest = deliveryColorFacets

var DeliveryFacetCountsForTest = deliveryFacetCounts

const DeliveryFlagsSourceNoneForTest = deliveryFlagsSourceNone

type DeliveryFreshnessVerdictForTest = deliveryFreshnessVerdict

func DeliveryFreshnessVerdictLastErrorForTest(v *deliveryFreshnessVerdict) *string {
	return v.lastError
}

func DeliveryHubCatchUpNowFuncForTest(v *DeliveryHub) func() { return v.catchUpNow }

var DeliveryHubEventPageForTest = (*DeliveryHub).eventPage

func DeliveryHubLifetimeForTest(v *DeliveryHub) context.Context { return v.Lifetime }

func DeliveryHubNoteThroughForTest(v *deliveryHubNote) int64 { return v.through }

func DeliveryHubRunningForTest(v *DeliveryHub) *duty.Work { return &v.running }

func DeliveryLiveClassesWithChangesOfForTest(v deliveryLiveClasses) []string { return v.withChanges }

type DeliveryLiveConnForTest = deliveryLiveConn

func DeliveryLiveEncodedRevsForTest(v *deliveryLiveEncoded) DeliveryLiveRevs { return v.revs }

var DeliveryLiveEncodedSnapshotForTest = deliveryLiveEncoded.snapshot

type DeliveryLiveSpecForTest = deliveryLiveSpec

var DeliveryMeasuresComputeForTest = deliveryMeasuresCompute

type DeliveryMeasuresResponseForTest = deliveryMeasuresResponse

const DeliveryNoSessionForTest = deliveryNoSession

var DeliveryPipelineComputeForTest = deliveryPipelineCompute

type DeliveryPipelinePRChecksForTest = deliveryPipelinePRChecks

type DeliveryPipelineResponseForTest = deliveryPipelineResponse

func DeliveryPopulationApplyRunsForTest(v *deliveryPopulation) []delivery.DeliveryRun {
	return v.applyRuns
}

type DeliveryPopulationFieldsForTest struct {
	Prs         []delivery.DeliveryPullRequest
	WindowRuns  []delivery.DeliveryRun
	WithWaiting bool
}

func DeliveryPopulationJobsByRunForTest(v *deliveryPopulation) *map[int64][]delivery.DeliveryRunJob {
	return &v.jobsByRun
}

var DeliveryPopulationNarrowedToForTest = deliveryPopulation.narrowedTo

func DeliveryPopulationWaitingForTest(v *deliveryPopulation) []delivery.DeliveryPullRequest {
	return v.waiting
}

func DeliveryPopulationWindowJobsForTest(v *deliveryPopulation) *map[int64][]delivery.DeliveryRunJob {
	return &v.windowJobs
}

func DeliveryPopulationWindowRunsForTest(v *deliveryPopulation) []delivery.DeliveryRun {
	return v.windowRuns
}

var DeliveryReconciledSourcesForTest = deliveryReconciledSources

const DeliveryReworkValueForTest = deliveryReworkValue

type DeliveryRowForTest = deliveryRow

func DeliveryRowValuesForTest(v *deliveryRow) map[string][]string { return v.values }

type DeliverySelectionForTest = deliverySelection

const DeliveryStaleAfterForTest = deliveryStaleAfter

var DeliveryTimelineComputeForTest = deliveryTimelineCompute

type DeliveryTimelineWithMeasuresForTest = deliveryTimelineWithMeasures

func DeliveryViewBodyForTest(v *deliveryView) *deliveryLiveEncoded { return v.body }

func DeliveryViewExpiryForTest(v *deliveryView) time.Time { return v.expiry }

type DeliveryViewFieldsForTest struct {
	Issues map[string]struct{}
	Spec   deliveryLiveSpec
}

func DeliveryViewHeardSessionsForTest(v *deliveryView) map[string]string { return v.heardSessions }

func DeliveryViewIssuesForTest(v *deliveryView) map[string]struct{} { return v.issues }

func DeliveryViewReadingForTest(v *deliveryView) bool { return v.reading }

var DeliveryViewTouchedByForTest = (*deliveryView).touchedBy

var DeployRecorderRowsAllowsForTest = DeployRecorderRows.allows

var DiffDeliveryBodyForTest = diffDeliveryBody

func HolderLivenessFetchedForTest(v *holderLiveness) bool { return v.fetched }

func HolderLivenessHolderForTest(v *holderLiveness) *envoy.Session { return v.holder }

type HubEventLogForTest = hubEventLog

func HubEventLogPositionForTest(v *hubEventLog) *int64 { return &v.position }

func HubEventLogTakenForTest(v *hubEventLog) *events.Taken { return &v.taken }

func HubGenerationEpochForTest(v *hubGeneration) int64 { return v.epoch }

func HubGenerationKnownForTest(v *hubGeneration) bool { return v.known }

func HubGenerationReadsForTest(v *hubGeneration) int { return v.reads }

func HubGenerationReadyForTest(v *hubGeneration) chan struct{} { return v.ready }

func HubGenerationSentForTest(v *hubGeneration) deliveryFreshnessVerdict { return v.sent }

func HubGenerationWakeWorkForTest(v *hubGeneration) chan struct{} { return v.wakeWork }

type HubHeardForTest = hubHeard

type HubInboxFieldsForTest struct {
	Filled chan struct{}
}

var HubInboxRetryForTest = (*hubInbox).retry

var HubInboxTakeForTest = (*hubInbox).take

var IssueComponentsEqualForTest = issueComponentsEqual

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

func NewDeliveryPopulationForTest(f DeliveryPopulationFieldsForTest) *deliveryPopulation {
	return &deliveryPopulation{prs: f.Prs, windowRuns: f.WindowRuns, withWaiting: f.WithWaiting}
}

var NewDeliveryRowForTest = newDeliveryRow

func NewDeliveryViewForTest(f DeliveryViewFieldsForTest) *deliveryView {
	return &deliveryView{issues: f.Issues, spec: f.Spec}
}

func NewHubInboxForTest(f HubInboxFieldsForTest) *hubInbox { return &hubInbox{filled: f.Filled} }

func NewLegionBoardPopulationForTest(f LegionBoardPopulationFieldsForTest) *legionBoardPopulation {
	return &legionBoardPopulation{cards: f.Cards, project: f.Project, telemetry: f.Telemetry}
}

func NewPipelinePopulationForTest(f PipelinePopulationFieldsForTest) *pipelinePopulation {
	return &pipelinePopulation{checks: f.Checks, deploys: f.Deploys}
}

func NewUndeliveredDocumentForTest(f UndeliveredDocumentFieldsForTest) *undeliveredDocument {
	return &undeliveredDocument{Id: f.Id, IssueKey: f.IssueKey, Kind: f.Kind, Primary: f.Primary, Project: f.Project, Slug: f.Slug}
}

func NewUndeliveredEventForTest(f UndeliveredEventFieldsForTest) *UndeliveredEvent {
	return &UndeliveredEvent{ArtifactID: f.ArtifactID, Document: f.Document, EventType: f.EventType, IssueKey: f.IssueKey, PostID: f.PostID, WrittenAt: f.WrittenAt}
}

var NextExpiryForTest = nextExpiry

var OptionalDeployJobTimingForTest = optionalDeployJobTiming

var PipelineNextExpiryForTest = pipelineNextExpiry

type PipelinePopulationFieldsForTest struct {
	Checks  delivery.RunsWithJobs
	Deploys delivery.RunsWithJobs
}

var PipelinePopulationNarrowedToForTest = pipelinePopulation.narrowedTo

var ProjectOwnerForTest = ProjectOwner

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

type UndeliveredEventFieldsForTest struct {
	ArtifactID *string
	Document   undeliveredDocument
	EventType  string
	IssueKey   *string
	PostID     string
	WrittenAt  time.Time
}

type UndeliveredEventForTest = UndeliveredEvent

var UndeliveredEventNameForTest = UndeliveredEvent.Name

var WriteIssueAdvancesForTest = writeIssueAdvances

type UnfetchableCounterForTest = unfetchableCounter

func UnfetchableCounterReadForTest(c *unfetchableCounter, ctx context.Context, pool *store.Pool) (read int64, err error) {
	counted, err := c.count(ctx, pool)
	return counted.read, err
}

// What the tests of delivery alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const DeliverySweepBatchForTest = deliverySweepBatch

func SweepCutoffAtForTest(v *SweepCutoff) time.Time { return v.At }

func SweepCutoffClockOfForTest(v SweepCutoff) clock.Clock { return v.Clock }

type SweepCutoffForTest = SweepCutoff

var SweepCutoffFromForTest = SweepCutoffFrom

type SweepCutoffKeyForTest = SweepCutoffKey
