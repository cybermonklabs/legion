//go:build testhooks

package access

import (
	"time"
)

// What the tests of conversations alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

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

const AgentStreamBufferBytesForTest = agentStreamBufferBytes

func AgentStreamReplayStateForTest(v *AgentStreamReplay) replayAnswer { return v.state }

const AgentStreamRetryForTest = agentStreamRetry

var AnswerReplyForTest = answerReply

var InboxReadReplyThreadsForTest = inboxReadReplyThreads

var InboxRestoreAgentThreadsForTest = inboxRestoreAgentThreads

var InboxRestoreReplyThreadsForTest = inboxRestoreReplyThreads

const LateStopAnswerWindowForTest = lateStopAnswerWindow

const LiveEndedDroppedForTest = liveEndedDropped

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

var NewLiveSocketForTest = newLiveSocket

func NewMyRepliesCursorForTest(f MyRepliesCursorFieldsForTest) *myRepliesCursor {
	return &myRepliesCursor{at: f.At, thread: f.Thread}
}

func NewPressTimeForTest(f PressTimeFieldsForTest) *PressTime {
	return &PressTime{at: f.At, done: f.Done}
}

func PressTimeDoneForTest(v *PressTime) chan struct{} { return v.done }

type PressTimeFieldsForTest struct {
	At   time.Time
	Done chan struct{}
}

type PressTimeForTest = PressTime

type ReplayAnswerForTest = replayAnswer

const ReplayUnansweredForTest = replayUnanswered

func RunningSubscriptionDoneForTest(v *runningSubscription) chan struct{} { return v.done }

type RunningSubscriptionForTest = runningSubscription

var ScanMyReplyAnswerForTest = scanMyReplyAnswer

var ScanMyReplyRowForTest = scanMyReplyRow

const StopAnswerWaitForTest = stopAnswerWait

const StopPressTimeQueryForTest = stopPressTimeQuery

const SubscriptionSessionColumnForTest = subscriptionSessionColumn

var WithAfterForTest = withAfter
