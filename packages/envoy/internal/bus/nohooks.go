//go:build !testhooks

package bus

import (
	"context"
	"time"

	"github.com/nats-io/nats.go"
)

func awaitFirstConnectGate() {}

func afterSeverReset() {}

func (*Client) streamReadStepForTest(streamReadStep) {}

func beforeHeldStateRead(*nats.Conn) {}

type testHooks struct{}

func (testHooks) ofClient() clientTestHooks { return clientTestHooks{} }

type clientTestHooks struct{}

func (*clientTestHooks) aroundReconnectWaitForTest(wait func(context.Context, <-chan struct{}) error) func(context.Context, <-chan struct{}) error {
	return wait
}

func (*clientTestHooks) jetStreamWatchTakenForTest() {}

func (*clientTestHooks) watchReadForTest(read func() connWatch) func() connWatch { return read }

func (*clientTestHooks) beforeStoredSendForTest(bool) {}

func (*clientTestHooks) beforeStoredResendForTest() {}

func (*clientTestHooks) beforeRequestSendForTest() {}

func (*clientTestHooks) beforeRequestFlushForTest() {}

func (*clientTestHooks) beforeRequestWaitForTest(<-chan struct{}) {}

func (*Client) publishAsyncTimeoutForTest(timeout time.Duration) time.Duration { return timeout }

func (*Client) orbitAckTimeoutForTest(timeout time.Duration) time.Duration { return timeout }

func (*Client) aroundAcknowledgedForTest(future nats.PubAckFuture, acknowledged func(nats.PubAckFuture) (StoredAck, time.Time, error)) (StoredAck, time.Time, error) {
	return acknowledged(future)
}

func (*clientTestHooks) requestExpiryForTest(expiry <-chan struct{}, _ time.Time) (<-chan struct{}, requestFlushHook) {
	return expiry, requestFlushHook{}
}

type requestFlushHook struct{}

func (requestFlushHook) settledForTest() {}

func (*clientTestHooks) beforeCoreSendFlushForTest() {}

func (*clientTestHooks) afterCoreSendFlushForTest() {}

func (*clientTestHooks) signalledRecordReadForTest(error) {}

func (*clientTestHooks) closedHookForTest() {}

func (*clientTestHooks) beforeSubjectsKeptForTest() {}

func (*Client) replyWaitBeginsForTest() {}

func (*Client) beforeConfirmedPublishForTest(context.Context) {}

func (*Client) afterInstallForTest(*nats.Conn) {}

func (*Client) lifeEndGateForTest() {}

func (*clientTestHooks) beforeCoreSubscriptionForTest() {}

func (*clientTestHooks) afterCoreSubscriptionForTest(*nats.Subscription) {}

type windowTestHooks struct{}

func (*windowTestHooks) beforeConnectionWaitForTest() {}

func (*windowTestHooks) afterConnectedForTest() {}

func (*windowTestHooks) afterPinCountReadForTest() {}

func (*windowTestHooks) afterRequestSubscribedForTest() {}

func (*windowTestHooks) afterRequestDeadlineSetForTest(time.Time) {}

func (*windowTestHooks) beforeFirstRequestWaitForTest(<-chan *nats.Msg) {}

func (*windowTestHooks) afterSizeCheckForTest() {}

func (*windowTestHooks) beforeRefusalForTest() {}

func (*windowTestHooks) beforeRefusalEnqueueForTest() {}

type lifeTestHooks struct{}

func (*lifeTestHooks) afterFollowedForTest() {}

func (*lifeTestHooks) afterCheckReadForTest() {}

func (*lifeTestHooks) afterReportTakenForTest(nats.Status) {}

type replyPathTestHooks struct{}

func (testHooks) ofReplyPath() replyPathTestHooks { return replyPathTestHooks{} }

func (*ReplyPath) afterStartForTest() {}

func (*replyPathTestHooks) beforeProbeForTest() {}

func (*replyPathTestHooks) aroundRefusalForTest(apply func(replyEvent) replyWork) func(replyEvent) replyWork {
	return apply
}

func fixtureConn(*nats.Conn) bool { return false }
