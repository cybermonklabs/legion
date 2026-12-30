//go:build testhooks

package core

import (
	"context"
	"encoding/json"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// What the tests of delivery alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const DeliveryCauseExpiryForTest = deliveryCauseExpiry

func BlankRelationshipTextForTest(value string, origins text.Origins, hidden map[string]bool) string {
	return readRelationshipText(value, origins, false).without(hidden)
}

var DeliveryColorCountsForTest = deliveryColorCounts

var DeliveryColorFacetsForTest = deliveryColorFacets

var DeliveryFacetCountsForTest = deliveryFacetCounts

const DeliveryFlagsSourceNoneForTest = deliveryFlagsSourceNone

type DeliveryFreshnessVerdictForTest = deliveryFreshnessVerdict

func DeliveryFreshnessVerdictLastErrorForTest(v *deliveryFreshnessVerdict) *string {
	return v.lastError
}

func DeliveryHubCatchUpNowFuncForTest(v *DeliveryHub) func() { return v.catchUpNow }

func DeliveryHubNoteThroughForTest(v *deliveryHubNote) int64 { return v.through }

var DeliveryHubReadForTest = (*DeliveryHub).read

func DeliveryHubRunningForTest(v *DeliveryHub) *duty.Work { return &v.running }

func DeliveryLiveClassesWithChangesOfForTest(v deliveryLiveClasses) []string { return v.withChanges }

type DeliveryIssueFieldsForTest struct {
	Components   []string
	PriorityFrom *string
	Title        string
}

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
	Groups      []delivery.SessionGroup
	Issues      map[string]DeliveryIssueFieldsForTest
	JobsByRun   map[int64][]delivery.DeliveryRunJob
	Prs         []delivery.DeliveryPullRequest
	Titles      map[string]string
	Waiting     []delivery.DeliveryPullRequest
	WindowJobs  map[int64][]delivery.DeliveryRunJob
	WindowRuns  []delivery.DeliveryRun
	WithWaiting bool
}

func DeliveryPopulationJobsByRunForTest(v *deliveryPopulation) *map[int64][]delivery.DeliveryRunJob {
	return &v.jobsByRun
}

var DeliveryPopulationNarrowedToForTest = deliveryPopulation.narrowedTo

func DeliveryPopulationShownForTest(v *deliveryPopulation) DeliveryPopulationFieldsForTest {
	issues := make(map[string]DeliveryIssueFieldsForTest, len(v.issues))
	for key, issue := range v.issues {
		issues[key] = DeliveryIssueFieldsForTest{Components: issue.components, PriorityFrom: issue.priorityFrom, Title: issue.title}
	}
	return DeliveryPopulationFieldsForTest{
		Groups: v.groups, Issues: issues, JobsByRun: v.jobsByRun, Prs: v.prs, Titles: v.titles, Waiting: v.waiting,
		WindowJobs: v.windowJobs, WindowRuns: v.windowRuns, WithWaiting: v.withWaiting,
	}
}

func DeliveryPopulationUnfetchableForTest(v *deliveryPopulation) int { return v.unfetchable }

func DeliveryPopulationUnownedP0ForTest(v *deliveryPopulation) []delivery.UnownedIssue {
	return v.unownedP0
}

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

func DeliveryViewReadBodyForTest(v *deliveryViewRead) json.RawMessage { return v.body.body }

func DeliveryViewReadingForTest(v *deliveryView) bool { return v.reading }

var DeliveryViewTouchedByForTest = (*deliveryView).touchedBy

var DeployRecorderRowsAllowsForTest = DeployRecorderRows.allows

var DiffDeliveryBodyForTest = diffDeliveryBody

var EventStreamRelayEndLockedForTest = (*EventStreamRelay).endLocked

func HolderLivenessFetchedForTest(v *holderLiveness) bool { return v.fetched }

func HolderLivenessHolderForTest(v *holderLiveness) *envoy.Session { return v.holder }

func HubGenerationEpochForTest(v *hubGeneration) int64 { return v.epoch }

func HubGenerationKnownForTest(v *hubGeneration) bool { return v.known }

func HubGenerationReadyForTest(v *hubGeneration) chan struct{} { return v.ready }

func HubGenerationSentForTest(v *hubGeneration) deliveryFreshnessVerdict { return v.sent }

func HubGenerationWakeWorkForTest(v *hubGeneration) chan struct{} { return v.wakeWork }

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
	issues := make(map[string]deliveryIssue, len(f.Issues))
	for key, issue := range f.Issues {
		issues[key] = deliveryIssue{components: issue.Components, priorityFrom: issue.PriorityFrom, title: issue.Title}
	}
	return &deliveryPopulation{
		groups: f.Groups, issues: issues, jobsByRun: f.JobsByRun, prs: f.Prs, titles: f.Titles, waiting: f.Waiting,
		windowJobs: f.WindowJobs, windowRuns: f.WindowRuns, withWaiting: f.WithWaiting,
	}
}

var NewDeliveryRowForTest = newDeliveryRow

func NewDeliveryViewForTest(f DeliveryViewFieldsForTest) *deliveryView {
	return &deliveryView{issues: f.Issues, spec: f.Spec}
}

func NewHubGenerationForTest(lifetime context.Context) *hubGeneration {
	return &hubGeneration{ctx: lifetime}
}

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

func PipelinePopulationChecksForTest(v *pipelinePopulation) *delivery.RunsWithJobs { return &v.checks }

type PipelinePopulationFieldsForTest struct {
	Checks  delivery.RunsWithJobs
	Deploys delivery.RunsWithJobs
}

var PipelinePopulationNarrowedToForTest = pipelinePopulation.narrowedTo

const ProjectAloneSuffixForTest = projectAloneSuffix

var ProjectOwnerForTest = ProjectOwner

var ProvesServiceAloneForTest = provesServiceAlone

func RuleCallerActorForTest(v *RuleCaller) model.Actor { return v.Actor }

func RuleCallerBrokerForTest(v *RuleCaller) bool { return v.Broker }

const ScopedDeliveryFreshnessErrorForTest = scopedDeliveryFreshnessError

var ServerProjectDeliveryCheckRunsForTest = (*Server).projectDeliveryCheckRuns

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
