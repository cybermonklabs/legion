//go:build testhooks

package api

import (
	"context"
	apiMoveContext "context"

	"time"

	pgx "github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	apiMoveModel "github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
)

// What the tests of delivery alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type CapabilityCheckRequestForTest = capabilityCheckRequest

func MergeBotGroupV2OfForTest(group mergebot.Group, viewer model.Viewer) apidelivery.MergeBotGroupV2 {
	return apidelivery.MergeBotGroupV2Of(group, apidelivery.MergeBotSightOf(viewer, map[int]bool{}, apidelivery.MergeBotGroupPulls([]mergebot.Group{group})))
}

var ServerAnswerPartiesReachedForTest = (*server).answerPartiesReached

func ServerBroadcastResolveBudgetForTest(v *server) *time.Duration { return &v.BroadcastResolveBudget }

var ServerFetchHolderLivenessForTest = (*server).FetchHolderLiveness

var ServerMentionResolutionForForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 conversations.PostWriter, arg2 conversations.ResolvedMention, arg3 *model.CommentDelivery) (conversations.ResolvedMention, *string) {
	return (&conversations.Server{Server: apiMoveServer.Server}).MentionResolutionFor(arg0, arg1, arg2, arg3)
}

var ServerPrepareDeliveryAudienceForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 conversations.ResolvedDelivery) (conversations.PreparedDelivery, conversations.SendOutcome) {
	return (&conversations.Server{Server: apiMoveServer.Server}).PrepareDeliveryAudience(arg0, arg1)
}

var ServerQueueUndeliveredForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 pgx.Tx, arg2 rolesend.End) (apiMoveModel.CommitComment, error) {
	return (&conversations.Server{Server: apiMoveServer.Server}).QueueUndelivered(arg0, arg1, arg2)
}

var ServerReadDeliveryPopulationForTest = (*server).ReadDeliveryPopulation

var ServerReadPipelinePopulationForTest = (*server).ReadPipelinePopulation

func ServerSettleOwedDeliveriesFuncForTest(v *server) func(ctx context.Context) error {
	return (&conversations.Server{Server: v.Server}).SettleOwedDeliveries
}

var ServerSettleSupersededMentionsForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context) error {
	return (&conversations.Server{Server: apiMoveServer.Server}).SettleSupersededMentions(arg0)
}

var ServerSettleUndeliverableForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context) error {
	return (&conversations.Server{Server: apiMoveServer.Server}).SettleUndeliverable(arg0)
}

var ServerSettleUndeliverableMentionForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 conversations.UndeliverableAttempt) (bool, error) {
	return (&conversations.Server{Server: apiMoveServer.Server}).SettleUndeliverableMention(arg0, arg1)
}

func ServerSweepBatchForTest(v *server) *int { return &v.SweepBatch }

var ServerSweepBatchSizeForTest = (*server).SweepBatchSize

var ServerUndeliverableDeliveriesForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context) ([]conversations.UndeliverableAttempt, bool, error) {
	return (&conversations.Server{Server: apiMoveServer.Server}).UndeliverableDeliveries(arg0)
}
