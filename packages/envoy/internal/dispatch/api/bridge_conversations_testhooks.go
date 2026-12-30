//go:build testhooks

package api

import (
	"context"
	"net/http"
	apiMoveTime "time"

	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveCore "github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// What the tests of conversations alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var CommentPostAttemptsReadForTest = conversations.CommentPostAttempts.Read

func EventStreamRelayServerForTest(v *core.EventStreamRelay) *server {
	return func(state *core.Server) *server {
		if state == nil {
			return nil
		}
		return &server{Server: state}
	}(v.Server)
}

type LiveUpgradeResolvedKeyForTest = liveUpgradeResolvedKey

var MessagePostAttemptsReadForTest = conversations.MessagePostAttempts.Read

var ServerCommentListAnswerForTest = (*server).CommentListAnswer

var ServerCreateBroadcastForTest = func(apiMoveServer *server, arg0 http.ResponseWriter, arg1 *http.Request) {
	(&apiaccess.Server{Server: apiMoveServer.Server}).CreateBroadcast(arg0, arg1)
}

var ServerCreateStoredMessageForTest = (*server).CreateStoredMessage

func ServerEscapeNoticePartiesForTest(v *server) *func(string) string { return &v.EscapeNoticeParties }

var ServerKeyedRunLimitForTest = func(apiMoveServer *server) apiMoveTime.Duration {
	return (&apiaccess.Server{Server: apiMoveServer.Server}).KeyedRunLimit()
}

var ServerLiveSocketAgeForTest = func(apiMoveServer *server) apiMoveTime.Duration {
	return (&apiaccess.Server{Server: apiMoveServer.Server}).LiveSocketAge()
}

var ServerLoadOwnerCommentsForTest = (*server).LoadOwnerComments

var ServerReadEventsAfterIDForTest = func(apiMoveServer *server, arg0 context.Context, arg1 model.Actor, arg2 int64, arg3 int64, arg4 int) ([]model.Event, error) {
	return (&apiaccess.Server{Server: apiMoveServer.Server}).ReadEventsAfterID(arg0, arg1, arg2, arg3, arg4)
}

var ServerRecordCommentIntentResolutionForTest = func(apiMoveServer *server, arg0 context.Context, arg1 model.DeliveryIntent, arg2 model.Comment, arg3 conversations.ResolvedMention, arg4 conversations.AttemptClaim, arg5 *string) (model.CommentDelivery, conversations.AttemptClaim, bool, error) {
	return (&conversations.Server{Server: apiMoveServer.Server}).RecordCommentIntentResolution(arg0, arg1, arg2, arg3, arg4, arg5)
}

var ServerReplayAgentStreamForTest = func(apiMoveServer *server, arg0 context.Context, arg1 agentstream.Source, arg2 string) apiaccess.AgentStreamReplay {
	return (&apiaccess.Server{Server: apiMoveServer.Server}).ReplayAgentStream(arg0, arg1, arg2)
}

var ServerSendResolvedDeliveryForTest = func(apiMoveServer *server, arg0 context.Context, arg1 conversations.PreparedDelivery) conversations.SendOutcome {
	return (&conversations.Server{Server: apiMoveServer.Server}).SendResolvedDelivery(arg0, arg1)
}

var ServerStartAgentSubscriptionForTest = func(apiMoveServer *server, arg0 context.Context, arg1 apiMoveCore.LiveStreamer, arg2 string, arg3 string) apiMoveCore.LiveSubscription {
	return (&apiaccess.Server{Server: apiMoveServer.Server}).StartAgentSubscription(arg0, arg1, arg2, arg3)
}

var ServerWaitForAgentStopForTest = func(apiMoveServer *server, arg0 context.Context, arg1 model.Actor, arg2 string, arg3 string, arg4 apiMoveTime.Time, arg5 apiMoveTime.Time, arg6 *apiaccess.PressTime) (agentstream.Frame, error) {
	return (&apiaccess.Server{Server: apiMoveServer.Server}).WaitForAgentStop(arg0, arg1, arg2, arg3, arg4, arg5, arg6)
}

var ServerWarmCommentListsForTest = func(apiMoveServer *server, arg0 context.Context, arg1 conversations.CommentListWarmPlan) {
	(&conversations.Server{Server: apiMoveServer.Server}).WarmCommentLists(arg0, arg1)
}
