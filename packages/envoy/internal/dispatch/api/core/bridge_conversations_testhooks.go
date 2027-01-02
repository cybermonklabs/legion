//go:build testhooks

package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
)

// What the tests of conversations alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func AgentFrameTimingClosingForTest(v *AgentFrameTiming) int { return v.Closing }

var AgentFrameTimingRelayForTest = AgentFrameTiming.relay

var ErrLiveSocketClosedForTest = errLiveSocketClosed

func HubGenerationConnsForTest(v *hubGeneration) map[deliveryLiveConn]map[string]*deliverySub {
	return v.conns
}

var LiveSocketAwaitPongForTest = (*LiveSocket).AwaitPong

const LiveSocketCloseWaitForTest = LiveSocketCloseWait

var LiveSocketEndedForTest = (*LiveSocket).Ended

type LiveSocketFieldsForTest struct {
	Closed chan struct{}
	Stream chan LiveStreamFrame
}

var LiveSocketOverflowedForTest = (*LiveSocket).overflowed

func LiveSocketOverflowedFuncForTest(v *LiveSocket) func() bool { return v.overflowed }

const LiveSocketQueueForTest2 = LiveSocketQueue

func LiveSocketStopReadDeadlineFuncForTest(v *LiveSocket) func() { return v.StopReadDeadline }

const LiveSocketWriteWaitForTest = liveSocketWriteWait

type LiveStreamFrameForTest = LiveStreamFrame

type LiveSubscriptionStreamForTest = LiveSubscriptionStream

func NewLiveSocketForTest2(f LiveSocketFieldsForTest) *LiveSocket {
	return &LiveSocket{Closed: f.Closed, Stream: f.Stream}
}

func RosterCacheBuiltForTest(v *RosterCache) *RouteRoster { return &v.built }

func RouteRosterSessionsForTest(v *RouteRoster) []envoy.Session { return v.Sessions }

var SubscriptionOwnerColumnForTest = SubscriptionOwnerColumn
