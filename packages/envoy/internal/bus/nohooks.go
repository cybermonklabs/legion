//go:build !testhooks

package bus

import (
	"context"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

func awaitFirstConnectGate() {}

func afterSeverReset() {}

func (*Client) streamReadStepForTest(streamReadStep) {}

func beforeHeldStateRead(*nats.Conn) {}

func afterDefiniteAskFlush(*nats.Conn) {}

func afterDefiniteAskFlushAnswered(*nats.Conn) {}

func beforeDefiniteAskFlush(*nats.Conn) {}

func beforeDefiniteFlush(*nats.Conn) {}

func afterDefiniteFlush(*nats.Conn) {}

func afterDefiniteAskPublish(*nats.Conn) {}

func beforeDefiniteRefusalHeard(*nats.Conn, error) {}

func beforeDefiniteRepliesDropForTest(string) {}

func beforeDefiniteInboxReadForTest(string, *nats.Subscription) {}

func beforeOwnReplyReadForTest(string) {}

func beforeNotificationReplyReadForTest(string, string, *notificationReplies) {}

func afterNotificationRepliesEmptyForTest(context.Context, *notificationReplies) {}

func beforeNamingForTest(context.Context, error) {}

func answerInHandForTest(context.Context) {}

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

func (*clientTestHooks) beforeDefiniteDialForTest(context.Context) {}

func (*clientTestHooks) definiteEndForTest(context.Context) {}

func (*clientTestHooks) beforeDefiniteSelectForTest(context.Context, func() bool) {}

func (*clientTestHooks) beforeDefiniteSettleForTest(context.Context) {}

func (*clientTestHooks) beforeDefiniteRefusedSelectForTest(context.Context, func() bool) {}

func (*clientTestHooks) definiteRefusedWakeForTest(refusedWake) {}

func (*clientTestHooks) beforeDefiniteFlushForTest(*nats.Conn) {}

func (*clientTestHooks) beforeDefiniteStatusForTest(*nats.Conn) {}

func (*clientTestHooks) openedDefiniteForTest(*nats.Conn) {}

func (*clientTestHooks) closeDefiniteForTest(nc *nats.Conn) { nc.Close() }

func (*clientTestHooks) closedHookForTest() {}

func (*clientTestHooks) beforeSubjectsKeptForTest() {}

func (*clientTestHooks) forwardWaitBoundForTest(context.Context) {}

func (*clientTestHooks) beforeForwardRepeatTakenForTest(func() bool) {}

func (*clientTestHooks) beforeStoredReadSelectForTest(context.Context, func() bool) {}

func (*Client) afterPublishTransportForTest(string, bool) {}

func (*Client) replyWaitBeginsForTest() {}

func (*Client) beforeConfirmedPublishForTest(context.Context) {}

func (*Client) beforeArmForTest(string) {}

func (*Client) afterConfirmFlushForTest(string) {}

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

func (*windowTestHooks) acknowledgementWaitForTest(future nats.PubAckFuture) nats.PubAckFuture {
	return future
}

func (*windowTestHooks) beforeDefiniteAnswerSelectForTest(func() bool) {}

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

type sessionTestHooks struct{}

func (*SessionConsumers) aroundCreateForTest(_ string, send func() (*jetstream.ConsumerInfo, error)) func() (*jetstream.ConsumerInfo, error) {
	return send
}

func (*SessionConsumers) aroundUpdateForTest(_ string, send func() (*jetstream.ConsumerInfo, error)) func() (*jetstream.ConsumerInfo, error) {
	return send
}

func (*SessionConsumers) aroundInfoForTest(_ string, read func() (*jetstream.ConsumerInfo, error)) func() (*jetstream.ConsumerInfo, error) {
	return read
}

func (*SessionConsumers) aroundDeleteForTest(_ string, send func() error) func() error { return send }

func (*SessionConsumers) aroundResumeRecordForTest(_ string, publish func() (StoredAck, error)) func() (StoredAck, error) {
	return publish
}

func (*SessionConsumers) afterBarrierQueuedForTest() {}

func (*SessionConsumers) afterStreamReadForTest(state sessionStreamState) sessionStreamState {
	return state
}

type requeueHooks struct{}

func (*SessionConsumers) requeueHooksNow() requeueHooks { return requeueHooks{} }

func (requeueHooks) afterShortAckWait(short, _ time.Duration) time.Duration { return short }

func (requeueHooks) afterShortUpdate(_ context.Context, err error) error { return err }

func (requeueHooks) aroundWait(_ context.Context, wait func() error) func() error { return wait }

type pullTestHooks struct{}

func (*SessionConsumers) pullHooksForTest() pullTestHooks { return pullTestHooks{} }

func (*pullTestHooks) beforeWaitForTest() {}

func (*pullTestHooks) afterFlushForTest(context.Context, error) {}

func (*pullTestHooks) afterDrainBegunForTest() {}

func (*pullTestHooks) beforeNextPullForTest(string) {}

func fixtureConn(*nats.Conn) bool { return false }
