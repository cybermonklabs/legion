//go:build testhooks

package api

import (
	"context"
	"encoding/json"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// What the tests of delivery alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type CoveredRepositoryForTest = coveredRepository

func DecodeLiveResumeForTest[T any](raw json.RawMessage) (*T, error) { return decodeLiveResume[T](raw) }

const DeliveryCauseExpiryForTest = deliveryCauseExpiry

var DeliveryColorCountsForTest = deliveryColorCounts

var DeliveryColorFacetsForTest = deliveryColorFacets

var DeliveryFacetCountsForTest = deliveryFacetCounts

const DeliveryFlagsSourceNoneForTest = deliveryFlagsSourceNone

type DeliveryFreshnessVerdictForTest = deliveryFreshnessVerdict

func DeliveryFreshnessVerdictLastErrorForTest(v *deliveryFreshnessVerdict) *string {
	return v.lastError
}

func DeliveryHubCatchUpNowFuncForTest(v *deliveryHub) func() { return v.catchUpNow }

func DeliveryHubLifetimeForTest(v *deliveryHub) context.Context { return v.lifetime }

func DeliveryHubNoteThroughForTest(v *deliveryHubNote) int64 { return v.through }

func DeliveryHubRunningForTest(v *deliveryHub) *duty.Work { return &v.running }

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

type DeliveryRankOrderForTest = deliveryRankOrder

type DeliveryRankOrderUnreadForTest = deliveryRankOrderUnread

type DeliveryRankUnreadForTest = deliveryRankUnread

var DeliveryReconciledSourcesForTest = deliveryReconciledSources

const DeliveryReworkValueForTest = deliveryReworkValue

type DeliveryRowForTest = deliveryRow

func DeliveryRowValuesForTest(v *deliveryRow) map[string][]string { return v.values }

type DeliverySelectionForTest = deliverySelection

const DeliveryStaleAfterForTest = deliveryStaleAfter

const DeliverySweepBatchForTest = deliverySweepBatch

const DeliverySweepWorkersForTest = deliverySweepWorkers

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

type DeployResponseForTest = deployResponse

var DiffDeliveryBodyForTest = diffDeliveryBody

type EditCommentInputForTest = editCommentInput

var ErrStaleFixFindingForTest = errStaleFixFinding

var EventStreamRelayEndLockedForTest = (*eventStreamRelay).endLocked

type ForwardMergesResponseForTest = forwardMergesResponse

var HasLiveResumeForTest = hasLiveResume

func HolderLivenessFetchedForTest(v *holderLiveness) bool { return v.fetched }

func HolderLivenessHolderForTest(v *holderLiveness) *envoy.Session { return v.holder }

func HubGenerationEpochForTest(v *hubGeneration) int64 { return v.epoch }

func HubGenerationKnownForTest(v *hubGeneration) bool { return v.known }

func HubGenerationReadyForTest(v *hubGeneration) chan struct{} { return v.ready }

func HubGenerationSentForTest(v *hubGeneration) deliveryFreshnessVerdict { return v.sent }

func HubGenerationWakeWorkForTest(v *hubGeneration) chan struct{} { return v.wakeWork }

const IntentPastBoundFormatForTest = intentPastBoundFormat

var IssueComponentsEqualForTest = issueComponentsEqual

type LegionBoardColumnForTest = legionBoardColumn

var LegionBoardColumnLabelsForTest = legionBoardColumnLabels

var LegionBoardComputeForTest = legionBoardCompute

type LegionBoardHeaderForTest = legionBoardHeader

type LegionBoardPopulationFieldsForTest struct {
	Cards     map[string][]legionBoardCard
	Project   string
	Telemetry legionBoardTelemetry
}

type LegionBoardWaitingForTest = legionBoardWaiting

var LiveAgentFrameForTest = liveAgentFrame

var LiveEndedForTest = liveEnded

var LiveHeartbeatForTest = liveHeartbeat

const MaxCommentMentionsForTest = maxCommentMentions

type MergeBotGroupV2ForTest = mergeBotGroupV2

var MergeBotGroupV2OfForTest = mergeBotGroupV2Of

type MergeBotGroupsV2ForTest = mergeBotGroupsV2

type MergeBotLeftOutV2ForTest = mergeBotLeftOutV2

type MergeBotMemberV2ForTest = mergeBotMemberV2

type MergeBotOutcomeV2ForTest = mergeBotOutcomeV2

type MergeBotRankBaseV2ForTest = mergeBotRankBaseV2

type MergeBotRankV2ForTest = mergeBotRankV2

type MergeBotRankedV2ForTest = mergeBotRankedV2

type MergeBotRetryPairV2ForTest = mergeBotRetryPairV2

type MergeBotRunV2ForTest = mergeBotRunV2

type MergeBotShadowCauseV2ForTest = mergeBotShadowCauseV2

type MergeBotShadowDifferenceV2ForTest = mergeBotShadowDifferenceV2

type MergeBotShadowFailureV2ForTest = mergeBotShadowFailureV2

type MergeBotShadowMemberV2ForTest = mergeBotShadowMemberV2

type MergeBotShadowRunV2FieldsForTest struct {
	BotVerdict    string
	Cause         *mergeBotShadowCauseV2
	Members       []mergeBotShadowMemberV2
	MergeBotRunV2 mergeBotRunV2
}

type MergeBotShadowRunV2ForTest = mergeBotShadowRunV2

type MergeBotShadowV2ForTest = mergeBotShadowV2

const MergeBotShadowWorkflowForTest = mergeBotShadowWorkflow

const MergeBotStagingBranchesForTest = mergeBotStagingBranches

type MergeBotStagingCancelV2ForTest = mergeBotStagingCancelV2

type MergeBotStagingLeftV2ForTest = mergeBotStagingLeftV2

type MergeBotStagingV2ForTest = mergeBotStagingV2

type MergeBotStagingsV2ForTest = mergeBotStagingsV2

var MergeBotTellBodyForTest = mergeBotTellBody

var MergeGroupMembersForTest = mergeGroupMembers

func MergeGroupReadAtForTest(v *mergeGroupRead) time.Time { return v.at }

func MergeGroupReadEntriesForTest(v *mergeGroupRead) []mergebot.QueueEntry { return v.entries }

func MergeGroupReadEntriesOfForTest(v mergeGroupRead) []mergebot.QueueEntry { return v.entries }

func MergeGroupReadsFirstForTest(v *mergeGroupReads) map[string]mergeGroupRead { return v.first }

func NewDeliveryPopulationForTest(f DeliveryPopulationFieldsForTest) *deliveryPopulation {
	return &deliveryPopulation{prs: f.Prs, windowRuns: f.WindowRuns, withWaiting: f.WithWaiting}
}

var NewDeliveryRowForTest = newDeliveryRow

func NewDeliveryViewForTest(f DeliveryViewFieldsForTest) *deliveryView {
	return &deliveryView{issues: f.Issues, spec: f.Spec}
}

func NewLegionBoardPopulationForTest(f LegionBoardPopulationFieldsForTest) *legionBoardPopulation {
	return &legionBoardPopulation{cards: f.Cards, project: f.Project, telemetry: f.Telemetry}
}

func NewMergeBotShadowRunV2ForTest(f MergeBotShadowRunV2FieldsForTest) *mergeBotShadowRunV2 {
	return &mergeBotShadowRunV2{BotVerdict: f.BotVerdict, Cause: f.Cause, Members: f.Members, mergeBotRunV2: f.MergeBotRunV2}
}

func NewPipelinePopulationForTest(f PipelinePopulationFieldsForTest) *pipelinePopulation {
	return &pipelinePopulation{checks: f.Checks, deploys: f.Deploys}
}

func NewUndeliveredDocumentForTest(f UndeliveredDocumentFieldsForTest) *undeliveredDocument {
	return &undeliveredDocument{id: f.Id, issueKey: f.IssueKey, kind: f.Kind, primary: f.Primary, project: f.Project, slug: f.Slug}
}

func NewUndeliveredEventForTest(f UndeliveredEventFieldsForTest) *undeliveredEvent {
	return &undeliveredEvent{artifactID: f.ArtifactID, document: f.Document, eventType: f.EventType, issueKey: f.IssueKey, postID: f.PostID, writtenAt: f.WrittenAt}
}

var NextExpiryForTest = nextExpiry

var OptionalDeployJobTimingForTest = optionalDeployJobTiming

var PipelineNextExpiryForTest = pipelineNextExpiry

type PipelinePopulationFieldsForTest struct {
	Checks  delivery.RunsWithJobs
	Deploys delivery.RunsWithJobs
}

var PipelinePopulationNarrowedToForTest = pipelinePopulation.narrowedTo

const PossiblySentSupersededTextForTest = possiblySentSupersededText

var ProjectOwnerForTest = projectOwner

var ProvesServiceAloneForTest = provesServiceAlone

var ReadUndeliveredEventForTest = readUndeliveredEvent

var ResponderEventForTest = responderEvent

var RoleOfAnotherProjectForTest = roleOfAnotherProject

var RunDeliveryResumeOnForTest = runDeliveryResumeOn

func ServerBroadcastResolveBudgetForTest(v *server) *time.Duration { return &v.broadcastResolveBudget }

var ServerFetchHolderLivenessForTest = (*server).fetchHolderLiveness

var ServerQueueUndeliveredForTest = (*server).queueUndelivered

var ServerReadDeliveryPopulationForTest = (*server).readDeliveryPopulation

var ServerReadPipelinePopulationForTest = (*server).readPipelinePopulation

var ServerRelayIntentForTest = (*server).relayIntent

func ServerSettleOwedDeliveriesFuncForTest(v *server) func(ctx context.Context) error {
	return v.settleOwedDeliveries
}

var ServerSettleSupersededMentionsForTest = (*server).settleSupersededMentions

var ServerSettleUndeliverableForTest = (*server).settleUndeliverable

var ServerSettleUndeliverableMentionForTest = (*server).settleUndeliverableMention

func ServerSweepBatchForTest(v *server) *int { return &v.sweepBatch }

var ServerSweepBatchSizeForTest = (*server).sweepBatchSize

var ServerUndeliverableDeliveriesForTest = (*server).undeliverableDeliveries

const ShadowBotRanCIForTest = shadowBotRanCI

const ShadowDayNotOverForTest = shadowDayNotOver

var ShadowDayStatusForTest = shadowDayStatus

var ShadowDifferencesForTest = shadowDifferences

const ShadowGroupsNotTestedForTest = shadowGroupsNotTested

const ShadowMembershipsUnknownForTest = shadowMembershipsUnknown

const ShadowNoGroupForTest = shadowNoGroup

const ShadowNoKnownCauseForTest = shadowNoKnownCause

const ShadowNoRunForTest = shadowNoRun

func SweepCutoffAtForTest(v *sweepCutoff) time.Time { return v.at }

func SweepCutoffClockOfForTest(v sweepCutoff) clock.Clock { return v.clock }

type SweepCutoffForTest = sweepCutoff

var SweepCutoffFromForTest = sweepCutoffFrom

type SweepCutoffKeyForTest = sweepCutoffKey

const TaskFixFindingIntentPrefixForTest = taskFixFindingIntentPrefix

func UndeliverableAttemptCauseForTest(v *undeliverableAttempt) string { return v.cause }

const UndeliverableDocumentGoneForTest = undeliverableDocumentGone

const UndeliverableMentionGoneForTest = undeliverableMentionGone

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

type UndeliveredEventForTest = undeliveredEvent

var UndeliveredEventNameForTest = undeliveredEvent.name

const UntriedSupersededTextForTest = untriedSupersededText

var WriteIssueAdvancesForTest = writeIssueAdvances
