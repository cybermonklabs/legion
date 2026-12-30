//go:build testhooks

package api

import (
	"context"
	"encoding/json"
	"time"

	"github.com/sjawhar/envoy/clock"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// What the tests of delivery alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type CapabilityCheckRequestForTest = capabilityCheckRequest

var CiPassesWithinForTest = ciPassesWithin

type CoveredRepositoryForTest = coveredRepository

func DecodeLiveResumeForTest[T any](raw json.RawMessage) (*T, error) { return decodeLiveResume[T](raw) }

type DeliveryRankOrderForTest = deliveryRankOrder

type DeliveryRankOrderUnreadForTest = deliveryRankOrderUnread

type DeliveryRankUnreadForTest = deliveryRankUnread

const DeliverySweepBatchForTest = deliverySweepBatch

const DeliverySweepWorkersForTest = deliverySweepWorkers

type DeployResponseForTest = deployResponse

type EditCommentInputForTest = editCommentInput

var ErrStaleFixFindingForTest = errStaleFixFinding

type ForwardMergesResponseForTest = forwardMergesResponse

var HasLiveResumeForTest = hasLiveResume

const IntentPastBoundFormatForTest = intentPastBoundFormat

var LeftUnsentForTest = sendOutcome.leftUnsent

var LiveAgentFrameForTest = liveAgentFrame

var LiveEndedForTest = liveEnded

var LoadCommentDeliveryForTest = loadCommentDelivery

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

func NewMergeBotShadowRunV2ForTest(f MergeBotShadowRunV2FieldsForTest) *mergeBotShadowRunV2 {
	return &mergeBotShadowRunV2{BotVerdict: f.BotVerdict, Cause: f.Cause, Members: f.Members, mergeBotRunV2: f.MergeBotRunV2}
}

func NewPreparedDeliveryForTest(resolved resolvedDelivery) *preparedDelivery {
	return &preparedDelivery{resolvedDelivery: resolved}
}

const PossiblySentSupersededTextForTest = possiblySentSupersededText

func PreparedDeliveryDeadlineForTest(v *preparedDelivery) *func() time.Time { return &v.deadline }

type PreparedDeliveryForTest = preparedDelivery

func PreparedDeliveryResolvedForTest(v *preparedDelivery) *resolvedDelivery {
	return &v.resolvedDelivery
}

func PreparedDeliveryThroughRoleServiceForTest(v *preparedDelivery) bool { return v.throughRoleService }

var ReadUndeliveredEventForTest = readUndeliveredEvent

var RecentCIPassesForTest = recentCIPasses

func ResolvedDeliveryProjectForTest(v *resolvedDelivery) *string { return &v.project }

func ResolvedMentionReachHeldForTest(v *ResolvedMention) bool { return v.reachHeld }

var ResponderEventForTest = responderEvent

var RoleOfAnotherProjectForTest = roleOfAnotherProject

var RunDeliveryResumeOnForTest = runDeliveryResumeOn

var ServerAnswerPartiesReachedForTest = (*server).answerPartiesReached

func ServerBroadcastResolveBudgetForTest(v *server) *time.Duration { return &v.BroadcastResolveBudget }

var ServerFetchHolderLivenessForTest = (*server).FetchHolderLiveness

var ServerMentionResolutionForForTest = (*server).mentionResolutionFor

var ServerPrepareDeliveryAudienceForTest = (*server).prepareDeliveryAudience

var ServerQueueUndeliveredForTest = (*server).queueUndelivered

var ServerReadDeliveryPopulationForTest = (*server).ReadDeliveryPopulation

var ServerReadPipelinePopulationForTest = (*server).ReadPipelinePopulation

func ServerSettleOwedDeliveriesFuncForTest(v *server) func(ctx context.Context) error {
	return v.settleOwedDeliveries
}

var ServerSettleSupersededMentionsForTest = (*server).settleSupersededMentions

var ServerSettleUndeliverableForTest = (*server).settleUndeliverable

var ServerSettleUndeliverableMentionForTest = (*server).settleUndeliverableMention

func ServerSweepBatchForTest(v *server) *int { return &v.SweepBatch }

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

const StoreReadPrefixForTest = storeReadPrefix

func SweepCutoffAtForTest(v *sweepCutoff) time.Time { return v.at }

func SweepCutoffClockOfForTest(v sweepCutoff) clock.Clock { return v.clock }

type SweepCutoffForTest = sweepCutoff

var SweepCutoffFromForTest = sweepCutoffFrom

type SweepCutoffKeyForTest = sweepCutoffKey

func UndeliverableAttemptCauseForTest(v *undeliverableAttempt) string { return v.cause }

const UndeliverableDocumentGoneForTest = undeliverableDocumentGone

const UndeliverableMentionGoneForTest = undeliverableMentionGone

const UntriedSupersededTextForTest = untriedSupersededText
