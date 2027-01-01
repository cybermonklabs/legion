//go:build testhooks

package api

import (
	"context"
	apiMoveContext "context"
	"net/http"
	apiMoveTime "time"

	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	apiMoveModel "github.com/sjawhar/envoy/internal/dispatch/model"
)

// What the tests of conversations alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var ServerCommentListAnswerForTest = func(s *server, ctx context.Context, who model.Actor, owner core.Owner, filter string, name string, trees bool, basis conversationkit.CommentListBasis) (*core.CommentList, error) {
	return conversationkit.Of(s.Server).CommentListAnswer(ctx, who, owner, filter, name, trees, basis)
}

var ServerCreateBroadcastForTest = func(apiMoveServer *server, arg0 http.ResponseWriter, arg1 *http.Request) {
	(&conversations.Server{Server: apiMoveServer.Server}).CreateBroadcast(arg0, arg1)
}

func ServerEscapeNoticePartiesForTest(v *server) *func(string) string { return &v.EscapeNoticeParties }

var ServerKeyedRunLimitForTest = func(apiMoveServer *server) apiMoveTime.Duration {
	return (&apiaccess.Server{Server: apiMoveServer.Server}).KeyedRunLimit()
}

var ServerLiveSocketAgeForTest = func(apiMoveServer *server) apiMoveTime.Duration {
	return (&apiaccess.Server{Server: apiMoveServer.Server}).LiveSocketAge()
}

var ServerLoadOwnerCommentsForTest = func(s *server, ctx context.Context, q core.Queryer, who model.Actor, scopeFor model.Actor, owner core.Owner, artifactFilter string) ([]model.Comment, error) {
	return conversationkit.Of(s.Server).LoadOwnerComments(ctx, q, who, scopeFor, owner, artifactFilter)
}

var ServerRecordCommentIntentResolutionForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 apiMoveModel.DeliveryIntent, arg2 apiMoveModel.Comment, arg3 conversations.ResolvedMention, arg4 conversations.AttemptClaim, arg5 *string) (apiMoveModel.CommentDelivery, conversations.AttemptClaim, bool, bool, error) {
	return (&conversations.Server{Server: apiMoveServer.Server}).RecordCommentIntentResolution(arg0, arg1, arg2, arg3, arg4, arg5)
}

var ServerReplayAgentStreamForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 agentstream.Source, arg2 string) apiaccess.AgentStreamReplay {
	return (&apiaccess.Server{Server: apiMoveServer.Server}).ReplayAgentStream(arg0, nil, arg1, arg2)
}

var ServerSendAgentMessageForTest = func(apiMoveServer *server, arg0 http.ResponseWriter, arg1 *http.Request, arg2 apiMoveModel.Actor, arg3 conversations.CreateAgentMessageInput) {
	(&conversations.Server{Server: apiMoveServer.Server}).SendAgentMessage(arg0, arg1, arg2, arg3)
}

var ServerSendResolvedDeliveryForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 conversations.PreparedDelivery) conversations.SendOutcome {
	return (&conversations.Server{Server: apiMoveServer.Server}).SendResolvedDelivery(arg0, arg1)
}

func ServerStartAgentSubscriptionForTest(v *server, ctx context.Context, stream core.LiveStreamer, sub, sessionID string) core.LiveSubscription {
	return (&apiaccess.Server{Server: v.Server}).StartAgentSubscription(model.WithSocketReader(ctx, model.ServerReader), stream, sub, sessionID)
}

var ServerWaitForAgentStopForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 apiMoveModel.Actor, arg2 string, arg3 string, arg4 apiMoveTime.Time, arg5 apiMoveTime.Time, arg6 *conversations.PressTime) (agentstream.Frame, error) {
	return (&conversations.Server{Server: apiMoveServer.Server}).WaitForAgentStop(arg0, arg1, arg2, arg3, arg4, arg5, arg6)
}

var ServerWarmCommentListsForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 conversations.CommentListWarmPlan) {
	(&conversations.Server{Server: apiMoveServer.Server}).WarmCommentLists(arg0, arg1)
}
