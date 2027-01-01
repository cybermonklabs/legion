//go:build testhooks

package api

import (
	"context"

	"time"

	pgx "github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
)

// What the tests of delivery alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var ServerAnswerPartiesReachedForTest = func(s *server, arg0 context.Context, arg1 model.Actor, arg2 string, arg3 []string) []string {
	return conversations.ServerAnswerPartiesReachedForTest(&conversations.Server{Server: s.Server}, arg0, arg1, arg2, arg3)
}

func ServerBroadcastResolveBudgetForTest(v *server) *time.Duration { return &v.BroadcastResolveBudget }

var ServerFetchHolderLivenessForTest = func(s *server, ctx context.Context, q core.Queryer, holder model.IssueClaim, viewer model.Viewer) (issuekit.HolderLiveness, error) {
	return issuekit.Of(s.Server).FetchHolderLiveness(ctx, q, holder, viewer)
}

var ServerMentionResolutionForForTest = func(s *server, arg0 context.Context, arg1 conversations.PostWriter, arg2 conversations.ResolvedMention, arg3 *model.CommentDelivery) (conversations.ResolvedMention, *string) {
	return (&conversations.Server{Server: s.Server}).MentionResolutionFor(arg0, arg1, arg2, arg3)
}

var ServerPrepareDeliveryAudienceForTest = func(s *server, arg0 context.Context, arg1 conversations.ResolvedDelivery) (conversations.PreparedDelivery, conversations.SendOutcome) {
	return (&conversations.Server{Server: s.Server}).PrepareDeliveryAudience(arg0, arg1)
}

var ServerQueueUndeliveredForTest = func(s *server, arg0 context.Context, arg1 pgx.Tx, arg2 rolesend.End) (model.CommitComment, error) {
	return (&conversations.Server{Server: s.Server}).QueueUndelivered(arg0, arg1, arg2)
}

var ServerReadDeliveryPopulationForTest = (*server).ReadDeliveryPopulation

var ServerReadPipelinePopulationForTest = (*server).ReadPipelinePopulation

func ServerSettleOwedDeliveriesFuncForTest(v *server) func(ctx context.Context) error {
	return (&conversations.Server{Server: v.Server}).SettleOwedDeliveries
}

var ServerSettleSupersededMentionsForTest = func(s *server, arg0 context.Context) error {
	return (&conversations.Server{Server: s.Server}).SettleSupersededMentions(arg0)
}

var ServerSettleUndeliverableForTest = func(s *server, arg0 context.Context) error {
	return (&conversations.Server{Server: s.Server}).SettleUndeliverable(arg0)
}

var ServerSettleUndeliverableMentionForTest = func(s *server, arg0 context.Context, arg1 conversations.UndeliverableAttempt) (bool, error) {
	return (&conversations.Server{Server: s.Server}).SettleUndeliverableMention(arg0, arg1)
}

func ServerSweepBatchForTest(v *server) *int { return &v.SweepBatch }

var ServerSweepBatchSizeForTest = func(s *server) int { return conversationkit.Of(s.Server).SweepBatchSize() }

var ServerUndeliverableDeliveriesForTest = func(s *server, arg0 context.Context) ([]conversations.UndeliverableAttempt, bool, error) {
	return (&conversations.Server{Server: s.Server}).UndeliverableDeliveries(arg0)
}
