//go:build testhooks

package access

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type AgentConversationReadForTest = agentConversationRead

const AgentEventResponderForTest = agentEventResponder

type AgentInterruptInputForTest = agentInterruptInput

type AgentMessageV2ForTest = agentMessageV2

const AgentStreamReplayTimeoutForTest = agentStreamReplayTimeout

const AgentStreamWatchIntervalForTest = agentStreamWatchInterval

const AgentTokenPrefixLengthForTest = agentTokenPrefixLength

type BroadcastReadForTest = BroadcastRead

type BroadcastTargetFieldsForTest struct {
	SessionID string
	Title     string
}

type BroadcastTargetForTest = BroadcastTarget

type DeliveryRankDecisionForTest = deliveryRankDecision

type DeliveryRankOrderRequestForTest = deliveryRankOrderRequest

type DeliveryRankRequestForTest = deliveryRankRequest

var FixedRelatedViewerForTest = fixedRelatedViewer

var HoldListedProjectForTest = HoldListedProject

var HoldsSegmentsForTest = HoldsSegments

const InboxDismissAgentPrefixForTest = inboxDismissAgentPrefix

const InboxDismissReplyPrefixForTest = inboxDismissReplyPrefix

const InboxReadLockThreadsForTest = inboxReadLockThreads

type KnownSessionsForTest = knownSessions

const LiveAgentViewForTest = LiveAgentView

const LiveEndedBehindForTest = liveEndedBehind

var LiveEventFrameForTest = liveEventFrame

const LiveEventsBufferForTest = liveEventsBuffer

var LiveEventsStartForTest = liveEventsStart

const LiveEventsViewForTest = LiveEventsView

var LockProvenSessionsForTest = lockProvenSessions

type MarkUpdatesV2ForTest = markUpdatesV2

const MaxLiveReplayForTest = maxLiveReplay

type MeInboxForTest = MeInbox

type MeV2ForTest = meV2

var MyAgentDismissedRowsQueryForTest = myAgentDismissedRowsQuery

var MyAgentPageQueryForTest = myAgentPageQuery

var MyRepliesCountQueryForTest = myRepliesCountQuery

const MyRepliesDismissedPageForTest = myRepliesDismissedPage

var MyRepliesDismissedPageQueryForTest = myRepliesDismissedPageQuery

var MyRepliesPageQueryForTest = myRepliesPageQuery

const MyRepliesStateInboxForTest = myRepliesStateInbox

const MyRepliesStateUnreadForTest = myRepliesStateUnread

var NewAgentTokenForTest = newAgentToken

func NewBroadcastTargetForTest(f BroadcastTargetFieldsForTest) *BroadcastTarget {
	return &BroadcastTarget{sessionID: f.SessionID, title: f.Title}
}

type PriorityReadAnswerForTest = priorityReadAnswer

var PriorityReadBatchForTest = priorityReadBatch

var PriorityReadQueryForTest = priorityReadQuery

const PriorityReadStatementTimeoutForTest = priorityReadStatementTimeout

type ProjectDefaultRepositoryForTest = projectDefaultRepository

type ProjectRankOrderAnswerForTest = projectRankOrderAnswer

const SelectNowQueryForTest = SelectNowQuery

type SessionAnswersV2ForTest = sessionAnswersV2

const SessionAnswersWindowForTest = sessionAnswersWindow
