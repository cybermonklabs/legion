//go:build testhooks

package access

import (
	"time"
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

const AgentEventFrameForTest = agentEventFrame

const AgentEventReplayForTest = agentEventReplay

type AgentFrameWireForTest = agentFrameWire

var AgentFrameWirePrepareForTest = (*agentFrameWire).prepare

const AgentLastActivityQueryForTest = agentLastActivityQuery

const AgentStreamBufferBytesForTest = agentStreamBufferBytes

func AgentStreamReplayStateForTest(v *AgentStreamReplay) replayAnswer { return v.state }

const AgentStreamRetryForTest = agentStreamRetry

const LiveEndedDroppedForTest = liveEndedDropped

const MaxLiveReplayBytesForTest = maxLiveReplayBytes

func NewAgentActivityForTest(f AgentActivityFieldsForTest) *agentActivity {
	return &agentActivity{lastActivity: f.LastActivity, openAsks: f.OpenAsks}
}

var NewLiveSocketForTest = newLiveSocket

type ReplayAnswerForTest = replayAnswer

const ReplayUnansweredForTest = replayUnanswered

func RunningSubscriptionDoneForTest(v *runningSubscription) chan struct{} { return v.done }

type RunningSubscriptionForTest = runningSubscription

const SubscriptionSessionColumnForTest = subscriptionSessionColumn
