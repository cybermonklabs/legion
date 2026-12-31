//go:build testhooks

package api

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/listenerwire"
)

// What the tests of conversations alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type AgentActivityFieldsForTest struct {
	LastActivity *time.Time
	OpenAsks     int
}

type AgentActivityForTest = agentActivity

func AgentActivityLastActivityForTest(v *agentActivity) *time.Time { return v.lastActivity }

func AgentActivityOpenAsksForTest(v *agentActivity) int { return v.openAsks }

var AgentAnswerRowForTest = agentAnswerRow

type AgentConversationMessageForTest = agentConversationMessage

var AgentConversationRootsCTEForTest = agentConversationRootsCTE

const AgentEventFrameForTest = agentEventFrame

const AgentEventReplayForTest = agentEventReplay

type AgentFrameWireForTest = agentFrameWire

var AgentFrameWirePrepareForTest = (*agentFrameWire).prepare

type AgentInterruptNoAnswerResponseForTest = agentInterruptNoAnswerResponse

type AgentInterruptResponseForTest = agentInterruptResponse

const AgentLastActivityQueryForTest = agentLastActivityQuery

func AgentMessageV2AgentConversationMessageForTest(v *agentMessageV2) agentConversationMessage {
	return v.agentConversationMessage
}

func AgentPublishRecorderStoredForTest(v *AgentPublishRecorder) []RecordedCopyForTest {
	stored := v.stored()
	copies := make([]RecordedCopyForTest, len(stored))
	for index, held := range stored {
		copies[index] = RecordedCopyForTest{Subject: held.subject, MsgID: held.msgID, Envelope: held.envelope}
	}
	return copies
}

const AgentStreamBufferBytesForTest = agentStreamBufferBytes

func AgentStreamReplayStateForTest(v *agentStreamReplay) replayAnswer { return v.state }

const AgentStreamRetryForTest = agentStreamRetry

const AgentStreamSightTimeoutForTest = agentStreamSightTimeout

var AnswerReplyForTest = answerReply

func AttemptClaimClaimedAtForTest(v *attemptClaim) *time.Time { return &v.claimedAt }

var CommentPostAttemptsReadForTest = commentPostAttempts.read

type CommentBodyBlockV2ForTest = commentBodyBlockV2

type CommentListWarmPlanFieldsForTest struct {
	Active      time.Duration
	Lists       int
	MinComments int
}

const DeletedPostDeliveryErrorForTest = deletedPostDeliveryError

func DeliveryTargetTitleForTest(v *deliveryTarget) string { return v.title }

type HandoffRedirectFieldsForTest struct {
	KeepForRole    string
	ListenerAnswer ResolvedMention
}

func HandoffRedirectListenerAnswerForTest(v *handoffRedirect[ResolvedMention]) *ResolvedMention {
	return &v.listenerAnswer
}

var InboxReadReplyThreadsForTest = inboxReadReplyThreads

var InboxRestoreAgentThreadsForTest = inboxRestoreAgentThreads.every

var InboxRestoreReplyThreadsForTest = inboxRestoreReplyThreads

var IntentMayRetryForTest = intentMayRetry

var IssueSubjectsForTest = issueSubjects

const LateStopAnswerWindowForTest = lateStopAnswerWindow

const ListenerUnreachablePrefixForTest = listenerUnreachablePrefix

const LiveEndedDroppedForTest = liveEndedDropped

type LiveUpgradeResolvedKeyForTest = liveUpgradeResolvedKey

const MaxLiveReplayBytesForTest = maxLiveReplayBytes

var MessagePostAttemptsReadForTest = messagePostAttempts.read

var HeldMyAgentPageQueryForTest = heldMyAgentPageQuery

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

func NewAgentActivityForTest(f AgentActivityFieldsForTest) *agentActivity {
	return &agentActivity{lastActivity: f.LastActivity, openAsks: f.OpenAsks}
}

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

func NewSystemFrameForTest(f SystemFrameFieldsForTest) systemFrame {
	return systemFrame{id: f.ID, body: f.Body, writer: f.Writer, key: f.Key, mode: f.Mode}
}

var OpenCommentDeliveryAttemptForTest = openCommentDeliveryAttempt

type PendingAttemptsReadForTest = pendingAttemptsRead

var PostHistoryOwnerForTest = postHistoryOwner

func PressTimeDoneForTest(v *pressTime) chan struct{} { return v.done }

type PressTimeFieldsForTest struct {
	At   time.Time
	Done chan struct{}
}

type PressTimeForTest = pressTime

var QueueDeletedPostSettlementForTest = queueDeletedPostSettlement

const ReceiptTimeoutTextForTest = receiptTimeoutText

type RecordedCopyForTest struct {
	Subject, MsgID string
	Envelope       contracts.Envelope
}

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

func ResolvedDeliveryFrameForTest(v *resolvedDelivery) *[]byte { return &v.frame }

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

var ServerCommentPageV2ForTest = (*server).CommentPageV2

var ServerCreateBroadcastForTest = (*server).createBroadcast

var ServerCreateStoredMessageForTest = (*server).CreateStoredMessage

func ServerEscapeNoticePartiesForTest(v *server) *func(string) string { return &v.EscapeNoticeParties }

var ServerKeyedRunLimitForTest = (*server).keyedRunLimit

var ServerLiveSocketAgeForTest = (*server).liveSocketAge

var ServerLoadOwnerCommentsForTest = (*server).LoadOwnerComments

var ServerRecordCommentIntentResolutionForTest = (*server).recordCommentIntentResolution

var ServerReplayAgentStreamForTest = (*server).replayAgentStream

var ServerSendResolvedDeliveryForTest = (*server).sendResolvedDelivery

var ServerSendSystemFrameForTest = (*server).sendSystemFrame

func ServerStartAgentSubscriptionForTest(v *server, ctx context.Context, stream core.LiveStreamer, sub, sessionID string) core.LiveSubscription {
	return v.startAgentSubscription(model.WithSocketReader(ctx, model.ServerReader), stream, sub, sessionID)
}

var ServerWaitForAgentStopForTest = (*server).waitForAgentStop

var ServerWarmCommentListsForTest = (*server).warmCommentLists

var SideQuestionFrameForTest = sideQuestionFrame

const StopAnswerWaitForTest = stopAnswerWait

const StopPressTimeQueryForTest = stopPressTimeQuery

const StoreUnconfirmedTextForTest = storeUnconfirmedText

const SubscriptionSessionColumnForTest = subscriptionSessionColumn

type SystemFrameFieldsForTest struct {
	ID, Body, Writer, Key, Mode string
}

var WithAfterForTest = withAfter
