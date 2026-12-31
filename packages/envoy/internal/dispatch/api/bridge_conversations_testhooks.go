//go:build testhooks

package api

import (
	"context"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// What the tests of conversations alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var CommentPostAttemptsReadForTest = conversations.CommentPostAttempts.Read

type LiveUpgradeResolvedKeyForTest = liveUpgradeResolvedKey

var MessagePostAttemptsReadForTest = conversations.MessagePostAttempts.Read

var ServerCommentListAnswerForTest = (*server).CommentListAnswer

var ServerCreateBroadcastForTest = func(s *server, arg0 http.ResponseWriter, arg1 *http.Request) {
	(&conversations.Server{Server: s.Server}).CreateBroadcast(arg0, arg1)
}

var ServerCreateStoredMessageForTest = (*server).CreateStoredMessage

func ServerEscapeNoticePartiesForTest(v *server) *func(string) string { return &v.EscapeNoticeParties }

var ServerKeyedRunLimitForTest = func(s *server) time.Duration {
	return (&apiaccess.Server{Server: s.Server}).KeyedRunLimit()
}

var ServerLiveSocketAgeForTest = func(s *server) time.Duration {
	return (&apiaccess.Server{Server: s.Server}).LiveSocketAge()
}

var ServerLoadOwnerCommentsForTest = (*server).LoadOwnerComments

var ServerRecordCommentIntentResolutionForTest = func(s *server, arg0 context.Context, arg1 model.DeliveryIntent, arg2 model.Comment, arg3 conversations.ResolvedMention, arg4 conversations.AttemptClaim, arg5 *string) (model.CommentDelivery, conversations.AttemptClaim, bool, error) {
	return (&conversations.Server{Server: s.Server}).RecordCommentIntentResolution(arg0, arg1, arg2, arg3, arg4, arg5)
}

var ServerReplayAgentStreamForTest = func(s *server, arg0 context.Context, arg1 agentstream.Source, arg2 string) apiaccess.AgentStreamReplay {
	return (&apiaccess.Server{Server: s.Server}).ReplayAgentStream(arg0, arg1, arg2)
}

var ServerSendResolvedDeliveryForTest = func(s *server, arg0 context.Context, arg1 conversations.PreparedDelivery) conversations.SendOutcome {
	return (&conversations.Server{Server: s.Server}).SendResolvedDelivery(arg0, arg1)
}

func ServerStartAgentSubscriptionForTest(v *server, ctx context.Context, stream core.LiveStreamer, sub, sessionID string) core.LiveSubscription {
	return (&apiaccess.Server{Server: v.Server}).StartAgentSubscription(model.WithSocketReader(ctx, model.ServerReader), stream, sub, sessionID)
}

var ServerWaitForAgentStopForTest = func(s *server, arg0 context.Context, arg1 model.Actor, arg2 string, arg3 string, arg4 time.Time, arg5 time.Time, arg6 *conversations.PressTime) (agentstream.Frame, error) {
	return (&conversations.Server{Server: s.Server}).WaitForAgentStop(arg0, arg1, arg2, arg3, arg4, arg5, arg6)
}

var ServerWarmCommentListsForTest = func(s *server, arg0 context.Context, arg1 conversations.CommentListWarmPlan) {
	(&conversations.Server{Server: s.Server}).WarmCommentLists(arg0, arg1)
}
