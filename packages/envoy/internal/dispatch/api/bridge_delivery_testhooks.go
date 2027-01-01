//go:build testhooks

package api

import (
	"context"
	apiMoveContext "context"

	"time"

	pgx "github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/conversations"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	apiMoveModel "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/rolesend"
)

// What the tests of delivery alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func ServerBroadcastResolveBudgetForTest(v *server) *time.Duration { return &v.BroadcastResolveBudget }

var ServerFetchHolderLivenessForTest = func(s *server, ctx context.Context, q core.Queryer, holder apiMoveModel.IssueClaim, viewer apiMoveModel.Viewer) (issuekit.HolderLiveness, error) {
	return issuekit.Of(s.Server).FetchHolderLiveness(ctx, q, holder, viewer)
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

var ServerSweepBatchSizeForTest = func(s *server) int { return conversationkit.Of(s.Server).SweepBatchSize() }

var ServerUndeliverableDeliveriesForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context) ([]conversations.UndeliverableAttempt, bool, error) {
	return (&conversations.Server{Server: apiMoveServer.Server}).UndeliverableDeliveries(arg0)
}
