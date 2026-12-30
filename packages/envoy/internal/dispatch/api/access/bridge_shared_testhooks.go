//go:build testhooks

package access

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const AgentEventResponderForTest = agentEventResponder

const AgentStreamReplayTimeoutForTest = agentStreamReplayTimeout

const AgentStreamWatchIntervalForTest = agentStreamWatchInterval

const AgentTokenPrefixLengthForTest = agentTokenPrefixLength

const DocumentProjectsByIDForTest = documentProjectsByID

var HoldListedProjectForTest = HoldListedProject

var HoldsSegmentsForTest = HoldsSegments

type KnownSessionsForTest = knownSessions

const LiveAgentViewForTest = LiveAgentView

const LiveEndedBehindForTest = liveEndedBehind

var LiveEventFrameForTest = liveEventFrame

const LiveEventsBufferForTest = liveEventsBuffer

var LiveEventsStartForTest = liveEventsStart

const LiveEventsViewForTest = LiveEventsView

var LockProvenSessionsForTest = lockProvenSessions

const MaxLiveReplayForTest = maxLiveReplay

type MeV2ForTest = MeV2

var NewAgentTokenForTest = newAgentToken

type ProjectDefaultRepositoryForTest = projectDefaultRepository

const SelectNowQueryForTest = SelectNowQuery

type UnsubscribeRequestForTest = unsubscribeRequest
