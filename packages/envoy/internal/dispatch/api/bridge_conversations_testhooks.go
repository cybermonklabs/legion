//go:build testhooks

package api

import (
	"container/list"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/listenerwire"
)

// What the tests of conversations alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type AcceptedDeliveryForTest = acceptedDelivery

type AgentConversationMessageForTest = agentConversationMessage

var AgentConversationRootsCTEForTest = agentConversationRootsCTE

const AgentEventFrameForTest = agentEventFrame

const AgentEventReplayForTest = agentEventReplay

func AgentFrameTimingClosingForTest(v *agentFrameTiming) int { return v.closing }

var AgentFrameTimingRelayForTest = agentFrameTiming.relay

type AgentFrameWireForTest = agentFrameWire

var AgentFrameWirePrepareForTest = (*agentFrameWire).prepare

type AgentInterruptNoAnswerResponseForTest = agentInterruptNoAnswerResponse

type AgentInterruptResponseForTest = agentInterruptResponse

const AgentLastActivityQueryForTest = agentLastActivityQuery

func AgentMessageV2AgentConversationMessageForTest(v *agentMessageV2) agentConversationMessage {
	return v.agentConversationMessage
}

const AgentStreamBufferBytesForTest = agentStreamBufferBytes

func AgentStreamReplayStateForTest(v *agentStreamReplay) replayAnswer { return v.state }

const AgentStreamRetryForTest = agentStreamRetry

var AnswerReplyForTest = answerReply

func AttemptClaimClaimedAtForTest(v *attemptClaim) *time.Time { return &v.claimedAt }

var BodyPersonMentionsForTest = bodyPersonMentions

type BroadcastRecoveryForTest = broadcastRecovery

type CommentBodyBlockV2ForTest = commentBodyBlockV2

func CommentListCacheEvictedForTest(v *commentListCache) int { return v.evicted }

type CommentListCacheForTest = commentListCache

var CommentListCacheGetForTest = (*commentListCache).get

func CommentListCacheHeldForTest(v *commentListCache) int64 { return v.held }

func CommentListCacheItemsForTest(v *commentListCache) map[commentListKey]*list.Element {
	return v.items
}

func CommentListCacheMuForTest(v *commentListCache) *sync.Mutex { return &v.mu }

func CommentListCacheOrderForTest(v *commentListCache) *list.List { return v.order }

var CommentListCachePutForTest = (*commentListCache).put

var CommentListContinuedByForTest = (*commentList).continuedBy

type CommentListEntryForTest = commentListEntry

func CommentListEntryKeyForTest(v *commentListEntry) *commentListKey { return &v.key }

type CommentListForTest = commentList

var CommentListGzippedForTest = (*commentList).gzipped

type CommentListKeyFieldsForTest struct {
	Filter string
	Owner  string
	Trees  bool
}

func CommentListKeyFilterForTest(v *commentListKey) string { return v.filter }

func CommentListKeyOwnerForTest(v *commentListKey) string { return v.owner }

type CommentListMarkFieldsForTest struct {
	Comment [16]byte
	Seq     int64
	Xmin    uint32
}

type CommentListMarkForTest = commentListMark

func CommentListPieceDeflatedForTest(v *commentListPiece) []byte { return v.deflated }

func CommentListPiecesForTest(v *commentList) []commentListPiece { return v.pieces }

var CommentListPlainForTest = (*commentList).plain

func CommentListRowEncodedForTest(v *commentListRow) []byte { return v.encoded }

type CommentListRowFieldsForTest struct {
	CreatedAt time.Time
	Encoded   []byte
	Id        string
}

type CommentListRowForTest = commentListRow

func CommentListRowIdForTest(v *commentListRow) string { return v.id }

func CommentListRowsForTest(v *commentList) []*commentListRow { return v.rows }

func CommentListSizeForTest(v *commentList) int { return v.size }

type CommentListStampFieldsForTest struct {
	Epoch     int64
	RaisedBy  uint32
	Storage   string
	Watermark int64
}

type CommentListStampForTest = commentListStamp

type CommentListWarmPlanFieldsForTest struct {
	Active      time.Duration
	Lists       int
	MinComments int
}

func CommentPartiesNamedForTest(v *commentParties) bool { return v.named }

var CommentPartiesOfForTest = commentPartiesOf

func CommentPartiesPeopleForTest(v *commentParties) []string { return v.people }

func CommentPartiesTargetsForTest(v *commentParties) []string { return v.targets }

var CommentPostAttemptsForTest = commentPostAttempts

var CommentStoreWriteRowNodeForTest = commentStoreWrite.rowNode

type CreateMessageInputForTest = createMessageInput

const DeletedPostDeliveryErrorForTest = deletedPostDeliveryError

func DeliveryTargetTitleForTest(v *deliveryTarget) string { return v.title }

var ErrLiveSocketClosedForTest = errLiveSocketClosed

var EventGapRereadDueForTest = (*eventGapReread).due

type EventGapRereadForTest = eventGapReread

var EventGapRereadScheduleForTest = (*eventGapReread).schedule

var EventGapRereadStopForTest = (*eventGapReread).stop

func EventGapRereadTimerForTest(v *eventGapReread) clock.Timer { return v.timer }

func EventGapRereadWaitForTest(v *eventGapReread) time.Duration { return v.wait }

const EventRelayGapMinForTest = eventRelayGapMin

const EventRelayRetryForTest = eventRelayRetry

func EventStreamRelayAfterReadForTest(v *eventStreamRelay) *func(safe int64, gap events.Gap) {
	return &v.afterRead
}

func EventStreamRelayAroundPageForTest(v *eventStreamRelay) *func() (ended func()) {
	return &v.aroundPage
}

func EventStreamRelayClockForTest(v *eventStreamRelay) *clock.Clock { return &v.clock }

func EventStreamRelayGapFallbackForTest(v *eventStreamRelay) *time.Duration { return &v.gapFallback }

func EventStreamRelayLagEveryForTest(v *eventStreamRelay) *time.Duration { return &v.lagEvery }

var EventStreamRelayMeasureLagForTest = (*eventStreamRelay).measureLag

func EventStreamRelayServerForTest(v *eventStreamRelay) *server { return v.server }

func EventStreamRelayStartingForTest(v *eventStreamRelay) chan struct{} { return v.starting }

func EventStreamRelayStartsReadForTest(v *eventStreamRelay) int { return v.startsRead }

var EventStreamRelayWindowForTest = (*eventStreamRelay).window

var GapRereadNowForTest = gapRereadNow

type HandoffRedirectFieldsForTest struct {
	KeepForRole    string
	ListenerAnswer ResolvedMention
}

func HandoffRedirectListenerAnswerForTest(v *handoffRedirect[ResolvedMention]) *ResolvedMention {
	return &v.listenerAnswer
}

func HubGenerationConnsForTest(v *hubGeneration) map[deliveryLiveConn]map[string]*deliverySub {
	return v.conns
}

var InboxReadReplyThreadsForTest = inboxReadReplyThreads

var InboxRestoreAgentThreadsForTest = inboxRestoreAgentThreads

var InboxRestoreReplyThreadsForTest = inboxRestoreReplyThreads

var IntentMayRetryForTest = intentMayRetry

var IssueSubscriberBasesForTest = issueSubscriberBases

const LateStopAnswerWindowForTest = lateStopAnswerWindow

const ListenerUnreachablePrefixForTest = listenerUnreachablePrefix

const LiveEndedDroppedForTest = liveEndedDropped

var LiveSocketAwaitPongForTest = (*liveSocket).awaitPong

const LiveSocketCloseWaitForTest = liveSocketCloseWait

var LiveSocketEndedForTest = (*liveSocket).ended

type LiveSocketFieldsForTest struct {
	Closed chan struct{}
	Stream chan liveStreamFrame
}

var LiveSocketOverflowedForTest = (*liveSocket).overflowed

func LiveSocketOverflowedFuncForTest(v *liveSocket) func() bool { return v.overflowed }

const LiveSocketQueueForTest2 = liveSocketQueue

var LiveSocketSetWaitForTest = (*liveSocketSet).wait

func LiveSocketSetWaitFuncForTest(v *liveSocketSet) func() { return v.wait }

func LiveSocketStopReadDeadlineFuncForTest(v *liveSocket) func() { return v.stopReadDeadline }

const LiveSocketWriteWaitForTest = liveSocketWriteWait

type LiveStreamFrameForTest = liveStreamFrame

type LiveSubscriptionStreamForTest = liveSubscriptionStream

type LiveUpgradeResolvedKeyForTest = liveUpgradeResolvedKey

const MaxDeliveryWindowForTest = maxDeliveryWindow

const MaxEventPageForTest = maxEventPage

const MaxLiveReplayBytesForTest = maxLiveReplayBytes

var MessagePostAttemptsForTest = messagePostAttempts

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

var NewCommentListForTest = newCommentList

func NewCommentListKeyForTest(f CommentListKeyFieldsForTest) *commentListKey {
	return &commentListKey{filter: f.Filter, owner: f.Owner, trees: f.Trees}
}

func NewCommentListMarkForTest(f CommentListMarkFieldsForTest) *commentListMark {
	return &commentListMark{comment: f.Comment, seq: f.Seq, xmin: f.Xmin}
}

func NewCommentListRowForTest(f CommentListRowFieldsForTest) *commentListRow {
	return &commentListRow{createdAt: f.CreatedAt, encoded: f.Encoded, id: f.Id}
}

func NewCommentListStampForTest(f CommentListStampFieldsForTest) *commentListStamp {
	return &commentListStamp{epoch: f.Epoch, raisedBy: f.RaisedBy, storage: f.Storage, watermark: f.Watermark}
}

func NewCommentListWarmPlanForTest(f CommentListWarmPlanFieldsForTest) *commentListWarmPlan {
	return &commentListWarmPlan{active: f.Active, lists: f.Lists, minComments: f.MinComments}
}

func NewHandoffRedirectForTest(f HandoffRedirectFieldsForTest) *handoffRedirect[ResolvedMention] {
	return &handoffRedirect[ResolvedMention]{keepForRole: f.KeepForRole, listenerAnswer: f.ListenerAnswer}
}

var NewLiveSocketForTest = newLiveSocket

func NewLiveSocketForTest2(f LiveSocketFieldsForTest) *liveSocket {
	return &liveSocket{closed: f.Closed, stream: f.Stream}
}

func NewMyRepliesCursorForTest(f MyRepliesCursorFieldsForTest) *myRepliesCursor {
	return &myRepliesCursor{at: f.At, thread: f.Thread}
}

func NewPreparedDeliveryForTest(f PreparedDeliveryFieldsForTest) *preparedDelivery {
	return &preparedDelivery{resolvedDelivery: f.ResolvedDelivery}
}

func NewPressTimeForTest(f PressTimeFieldsForTest) *pressTime {
	return &pressTime{at: f.At, done: f.Done}
}

func NewResolvedDeliveryForTest(f ResolvedDeliveryFieldsForTest) *resolvedDelivery {
	return &resolvedDelivery{body: f.Body, frame: f.Frame, idempotencyKey: f.IdempotencyKey, post: f.Post, route: f.Route, target: f.Target, wanted: f.Wanted}
}

var OpenCommentDeliveryAttemptForTest = openCommentDeliveryAttempt

const OwnAgentReplyLockRootForTest = ownAgentReplyLockRoot

type PendingAttemptsReadForTest = pendingAttemptsRead

var PostAttemptsReadForTest = postAttempts[model.CommentDelivery].read

var PostAttemptsReadForTest2 = postAttempts[model.MessageDelivery].read

var PostHistoryOwnerForTest = postHistoryOwner

func PreparedDeliveryConnectedOnlyForTest(v *preparedDelivery) *bool { return &v.connectedOnly }

func PreparedDeliveryDeadlineForTest(v *preparedDelivery) *func() time.Time { return &v.deadline }

type PreparedDeliveryFieldsForTest struct {
	ResolvedDelivery resolvedDelivery
}

type PreparedDeliveryForTest = preparedDelivery

func PressTimeDoneForTest(v *pressTime) chan struct{} { return v.done }

type PressTimeFieldsForTest struct {
	At   time.Time
	Done chan struct{}
}

type PressTimeForTest = pressTime

var QueueDeletedPostSettlementForTest = queueDeletedPostSettlement

var ReadOwnerCommentsAmongForTest = readOwnerCommentsAmong

const ReceiptTimeoutTextForTest = receiptTimeoutText

type RelayGenerationForTest = relayGeneration

func RelayGenerationWakeForTest(v *relayGeneration) chan struct{} { return v.wake }

type ReplayAnswerForTest = replayAnswer

const ReplayUnansweredForTest = replayUnanswered

type ReplyBlockReadForTest = replyBlockRead

type ResolvedDeliveryFieldsForTest struct {
	Body           string
	Frame          []byte
	IdempotencyKey string
	Post           listenerwire.DispatchPost
	Route          string
	Target         ResolvedMention
	Wanted         contracts.ExpectsReply
}

func ResolvedMentionRedirectForTest(v *ResolvedMention) *handoffRedirect[ResolvedMention] {
	return v.redirect
}

func RosterCacheBuiltForTest(v *rosterCache) *routeRoster { return &v.built }

func RouteRosterSessionsForTest(v *routeRoster) []envoy.Session { return v.sessions }

func RunningSubscriptionDoneForTest(v *runningSubscription) chan struct{} { return v.done }

type RunningSubscriptionForTest = runningSubscription

var ScanMyReplyAnswerForTest = scanMyReplyAnswer

var ScanMyReplyRowForTest = scanMyReplyRow

func SendOutcomeKeptForTest(v *sendOutcome) bool { return v.kept }

var SendOutcomeLeftUnsentForTest = sendOutcome.leftUnsent

var SendOutcomeObserveDeliveredForTest = sendOutcome.observeDelivered

func SendOutcomeReachedForTest(v *sendOutcome) string { return v.reached }

func SendOutcomeRefusedForTest(v *sendOutcome) *ResolvedMention { return v.refused }

var ServerCommentListAnswerForTest = (*server).commentListAnswer

var ServerCreateBroadcastForTest = (*server).createBroadcast

var ServerCreateStoredMessageForTest = (*server).createStoredMessage

func ServerEscapeNoticePartiesForTest(v *server) *func(string) string { return &v.escapeNoticeParties }

var ServerKeyedRunLimitForTest = (*server).keyedRunLimit

var ServerLiveSocketAgeForTest = (*server).liveSocketAge

var ServerLoadOwnerCommentsForTest = (*server).loadOwnerComments

var ServerRecordCommentIntentResolutionForTest = (*server).recordCommentIntentResolution

var ServerReplayAgentStreamForTest = (*server).replayAgentStream

var ServerSendResolvedDeliveryForTest = (*server).sendResolvedDelivery

var ServerStartAgentSubscriptionForTest = (*server).startAgentSubscription

var ServerWaitForAgentStopForTest = (*server).waitForAgentStop

var ServerWarmCommentListsForTest = (*server).warmCommentLists

type ShapedMessageForTest = shapedMessage

const StopAnswerWaitForTest = stopAnswerWait

const StopPressTimeQueryForTest = stopPressTimeQuery

const StoreUnconfirmedTextForTest = storeUnconfirmedText

type SubscriberForTest = subscriber

var SubscriptionOwnerColumnForTest = subscriptionOwnerColumn

type SubscriptionRemovedPayloadForTest = subscriptionRemovedPayload

const SubscriptionSessionColumnForTest = subscriptionSessionColumn

var UnsubscribeRequestsForTest = unsubscribeRequests

type UserAgentStatesForTest = userAgentStates

var WithAfterForTest = withAfter
