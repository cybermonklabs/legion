//go:build testhooks

package api

import (
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/listenerwire"
)

// What the tests of conversations alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var AgentCommentRootsForTest = agentCommentRoots

type AgentConversationMessageForTest = agentConversationMessage

const AgentEventFrameForTest = agentEventFrame

const AgentEventReplayForTest = agentEventReplay

type AgentFrameWireForTest = agentFrameWire

var AgentFrameWirePrepareForTest = (*agentFrameWire).prepare

type AgentInterruptNoAnswerResponseForTest = agentInterruptNoAnswerResponse

const AgentLastActivityQueryForTest = agentLastActivityQuery

func AgentMessageV2AgentConversationMessageForTest(v *agentMessageV2) agentConversationMessage {
	return v.agentConversationMessage
}

const AgentStreamBufferBytesForTest = agentStreamBufferBytes

func AgentStreamReplayStateForTest(v *agentStreamReplay) replayAnswer { return v.state }

const AgentStreamRetryForTest = agentStreamRetry

var AnswerReplyForTest = answerReply

func AttemptClaimClaimedAtForTest(v *attemptClaim) *time.Time { return &v.claimedAt }

var CommentAttemptsReadForTest = commentAttemptsRead

type CommentBodyBlockV2ForTest = commentBodyBlockV2

type CommentListWarmPlanFieldsForTest struct {
	Active      time.Duration
	Lists       int
	MinComments int
}

type CreateAgentMessageInputForTest = createAgentMessageInput

const DeletedPostDeliveryErrorForTest = deletedPostDeliveryError

func DeliveryTargetTitleForTest(v *deliveryTarget) string { return v.title }

func EventStreamRelayServerForTest(v *core.EventStreamRelay) *server {
	return func(state *core.Server) *server {
		if state == nil {
			return nil
		}
		return &server{Server: state}
	}(v.Server)
}

type HandoffRedirectFieldsForTest struct {
	KeepForRole    string
	ListenerAnswer ResolvedMention
}

func HandoffRedirectListenerAnswerForTest(v *handoffRedirect[ResolvedMention]) *ResolvedMention {
	return &v.listenerAnswer
}

var InboxReadReplyThreadsForTest = inboxReadReplyThreads

var InboxRestoreAgentThreadsForTest = inboxRestoreAgentThreads

var InboxRestoreReplyThreadsForTest = inboxRestoreReplyThreads

var IntentMayRetryForTest = intentMayRetry

var IssueSubscriberBasesForTest = issueSubscriberBases

const LateStopAnswerWindowForTest = lateStopAnswerWindow

const ListenerUnreachablePrefixForTest = listenerUnreachablePrefix

const LiveEndedDroppedForTest = liveEndedDropped

type LiveUpgradeResolvedKeyForTest = liveUpgradeResolvedKey

var LoadPendingIntentForTest = loadPendingIntent

const MaxLiveReplayBytesForTest = maxLiveReplayBytes

var MyAgentCountedInboxRowsQueryForTest = myAgentCountedInboxRowsQuery

var MyAgentDismissedForwardQueryForTest = myAgentDismissedForwardQuery

var MyAgentDismissedFromQueryForTest = myAgentDismissedFromQuery

var MyAgentInboxRowsQueryForTest = myAgentInboxRowsQuery

type MyRepliesCursorFieldsForTest struct {
	At     string
	Thread string
}

var MyRepliesDismissedForwardQueryForTest = myRepliesDismissedForwardQuery

var MyRepliesDismissedFromQueryForTest = myRepliesDismissedFromQuery

var MyRepliesInboxCountQueryForTest = myRepliesInboxCountQuery

var MyRepliesInboxPageQueryForTest = myRepliesInboxPageQuery

type MyThreadsV2ForTest = myThreadsV2

func NewCommentListWarmPlanForTest(f CommentListWarmPlanFieldsForTest) *commentListWarmPlan {
	return &commentListWarmPlan{active: f.Active, lists: f.Lists, minComments: f.MinComments}
}

func NewHandoffRedirectForTest(f HandoffRedirectFieldsForTest) *handoffRedirect[ResolvedMention] {
	return &handoffRedirect[ResolvedMention]{keepForRole: f.KeepForRole, listenerAnswer: f.ListenerAnswer}
}

var NewLiveSocketForTest = newLiveSocket

func NewMyRepliesCursorForTest(f MyRepliesCursorFieldsForTest) *myRepliesCursor {
	return &myRepliesCursor{at: f.At, thread: f.Thread}
}

func NewPressTimeForTest(f PressTimeFieldsForTest) *pressTime {
	return &pressTime{at: f.At, done: f.Done}
}

func NewResolvedDeliveryForTest(f ResolvedDeliveryFieldsForTest) *resolvedDelivery {
	return &resolvedDelivery{body: f.Body, frame: f.Frame, idempotencyKey: f.IdempotencyKey, post: f.Post, route: f.Route, target: f.Target, wanted: f.Wanted}
}

func NewResolvedMentionForTest(f ResolvedMentionFieldsForTest) *ResolvedMention {
	return &ResolvedMention{Delivery: f.Delivery, ResolveError: f.ResolveError, SessionID: f.SessionID, Target: f.Target, attemptSessionID: f.AttemptSessionID, redirect: f.Redirect}
}

var OpenCommentDeliveryAttemptForTest = openCommentDeliveryAttempt

type PendingAttemptsReadForTest = pendingAttemptsRead

func PressTimeDoneForTest(v *pressTime) chan struct{} { return v.done }

type PressTimeFieldsForTest struct {
	At   time.Time
	Done chan struct{}
}

type PressTimeForTest = pressTime

var QueueDeletedPostSettlementForTest = queueDeletedPostSettlement

type ReplayAnswerForTest = replayAnswer

const ReplayUnansweredForTest = replayUnanswered

func ResolvedDeliveryConnectedOnlyForTest(v *resolvedDelivery) *bool { return &v.connectedOnly }

type ResolvedDeliveryFieldsForTest struct {
	Body           string
	Frame          []byte
	IdempotencyKey string
	Post           listenerwire.DispatchPost
	Route          string
	Target         ResolvedMention
	Wanted         contracts.ExpectsReply
}

type ResolvedDeliveryForTest = resolvedDelivery

func ResolvedMentionRedirectForTest(v *ResolvedMention) *handoffRedirect[ResolvedMention] {
	return v.redirect
}

func RunningSubscriptionDoneForTest(v *runningSubscription) chan struct{} { return v.done }

type RunningSubscriptionForTest = runningSubscription

var ScanMyReplyAnswerForTest = scanMyReplyAnswer

var ScanMyReplyRowForTest = scanMyReplyRow

func SendOutcomeKeptForTest(v *sendOutcome) bool { return v.kept }

var SendOutcomeObserveDeliveredForTest = sendOutcome.observeDelivered

func SendOutcomeReachedForTest(v *sendOutcome) string { return v.reached }

func SendOutcomeRefusedForTest(v *sendOutcome) *ResolvedMention { return v.refused }

var ServerCommentListAnswerForTest = (*server).CommentListAnswer

var ServerCreateBroadcastForTest = (*server).createBroadcast

func ServerEscapeNoticePartiesForTest(v *server) *func(string) string { return &v.EscapeNoticeParties }

var ServerKeyedRunLimitForTest = (*server).keyedRunLimit

var ServerLiveSocketAgeForTest = (*server).liveSocketAge

var ServerLoadOwnerCommentsForTest = (*server).LoadOwnerComments

var ServerReadEventsAfterIDForTest = (*server).readEventsAfterID

var ServerRecordCommentIntentResolutionForTest = (*server).recordCommentIntentResolution

var ServerReplayAgentStreamForTest = (*server).replayAgentStream

var ServerSendAgentMessageForTest = (*server).sendAgentMessage

var ServerSendResolvedDeliveryForTest = (*server).sendResolvedDelivery

var ServerStartAgentSubscriptionForTest = (*server).startAgentSubscription

var ServerWaitForAgentStopForTest = (*server).waitForAgentStop

var ServerWarmCommentListsForTest = (*server).warmCommentLists

const StopAnswerWaitForTest = stopAnswerWait

const StopPressTimeQueryForTest = stopPressTimeQuery

const StoreUnconfirmedTextForTest = storeUnconfirmedText

const SubscriptionSessionColumnForTest = subscriptionSessionColumn

var WithAfterForTest = withAfter
