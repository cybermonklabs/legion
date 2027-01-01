//go:build testhooks

package access

// What the tests of conversations alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const AgentEventFrameForTest = agentEventFrame

const AgentEventReplayForTest = agentEventReplay

type AgentFrameWireForTest = agentFrameWire

var AgentFrameWirePrepareForTest = (*agentFrameWire).prepare

const AgentLastActivityQueryForTest = agentLastActivityQuery

var AgentOpenAsksQueryForTest = agentOpenAsksQuery

const AgentStreamBufferBytesForTest = agentStreamBufferBytes

const AgentStreamReplayBoundForTest = agentStreamReplayBound

func AgentStreamReplayStateForTest(v *AgentStreamReplay) replayAnswer { return v.state }

const AgentStreamRetryForTest = agentStreamRetry

const AgentStreamSightTimeoutForTest = agentStreamSightTimeout

const LiveEndedDroppedForTest = liveEndedDropped

const MaxLiveReplayBytesForTest = maxLiveReplayBytes

var NewLiveSocketForTest = newLiveSocket

type ReplayAnswerForTest = replayAnswer

const ReplayUnansweredForTest = replayUnanswered

func RunningSubscriptionDoneForTest(v *runningSubscription) chan struct{} { return v.done }

type RunningSubscriptionForTest = runningSubscription

const SubscriptionSessionColumnForTest = subscriptionSessionColumn
