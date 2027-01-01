//go:build testhooks

package access

import (
	"context"
	"time"
)

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const AgentEventResponderForTest = agentEventResponder

const AgentStreamReplayTimeoutForTest = agentStreamReplayTimeout

const AgentStreamWatchIntervalForTest = agentStreamWatchInterval

const AgentTokenPrefixLengthForTest = agentTokenPrefixLength

var BrokerDecisionCallForTest = brokerDecisionCall

var BrokerDismissalCallForTest = brokerDismissalCall

var BrokerGrantsCallForTest = brokerGrantsCall

var BrokerMachineLoginsCallForTest = brokerMachineLoginsCall

var BrokerPendingCallForTest = brokerPendingCall

var BrokerPendingCountCallForTest = brokerPendingCountCall

var BrokerWholePendingCallForTest = brokerWholePendingCall

var BrokerRevokeGrantCallForTest = brokerRevokeGrantCall

var BrokerRevokeMachineLoginCallForTest = brokerRevokeMachineLoginCall

var BrokerRevokeSignInCallForTest = brokerRevokeSignInCall

var BrokerSignInsCallForTest = brokerSignInsCall

var ErrSocketEventLogChangedForTest = errSocketEventLogChanged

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

func ReplayThroughForTest(s *Server, ctx context.Context, from, published int64, publishedAt time.Time, complete bool, behind int) (ids []int64, start int64, replayComplete bool, err error) {
	replay, err := s.replayThrough(ctx, from, published, publishedAt, complete, behind)
	for _, event := range replay.events {
		ids = append(ids, event.Event.ID)
	}
	return ids, replay.start, replay.complete, err
}

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var BrokerAccountRefusalsForTest = brokerAccountRefusals

type BrokerCallForTest = BrokerCall

var BrokerFixedMessagesForTest = BrokerFixedMessages

var BrokerLookupCallForTest = BrokerLookupCall

var BrokerNameForTest = brokerName

type BrokerRefusalV2ForTest = BrokerRefusalV2

type KnownSessionForTest = KnownSession

const ProjectPrivacyAckPatternForTest = ProjectPrivacyAckPattern

const ProjectPrivacyStatePatternForTest = ProjectPrivacyStatePattern

var SightNotFoundForTest = SightNotFound

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const SocketAccessRefreshIntervalForTest = socketAccessRefreshInterval
