//go:build testhooks

package access

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/dispatchops/me"
)

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const AgentEventResponderForTest = agentEventResponder

const AgentStreamReplayTimeoutForTest = agentStreamReplayTimeout

const AgentStreamWatchIntervalForTest = agentStreamWatchInterval

const AgentTokenPrefixLengthForTest = agentTokenPrefixLength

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

type MeV2ForTest = me.MeV2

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

type KnownSessionForTest = KnownSession

const ProjectPrivacyAckPatternForTest = ProjectPrivacyAckPattern

const ProjectPrivacyStatePatternForTest = ProjectPrivacyStatePattern

var SightNotFoundForTest = SightNotFound

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const SocketAccessRefreshIntervalForTest = socketAccessRefreshInterval
