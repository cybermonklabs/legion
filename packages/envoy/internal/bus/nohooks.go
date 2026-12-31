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

func (*clientTestHooks) reconnectWaitTickForTest(<-chan struct{}) (changed bool) { return false }

func (*clientTestHooks) jetStreamWatchTakenForTest() {}

func (*clientTestHooks) watchReadForTest(read func() connWatch) func() connWatch { return read }

func (*clientTestHooks) beforeStoredSendForTest(bool) {}

func (*clientTestHooks) beforeStoredResendForTest() {}

func (*clientTestHooks) beforeRequestSendForTest() {}

func (*clientTestHooks) beforeRequestFlushForTest() {}

func (*clientTestHooks) beforeRequestWaitForTest(<-chan struct{}) {}

func (*clientTestHooks) requestExpiryForTest(_ context.Context, expiry <-chan struct{}, _ time.Time) (<-chan struct{}, requestFlushHook) {
	return expiry, requestFlushHook{}
}

type requestFlushHook struct{}

func (requestFlushHook) settledForTest() {}

func (*clientTestHooks) beforeCoreSendFlushForTest() {}

func (*clientTestHooks) afterCoreSendFlushForTest() {}

func (*clientTestHooks) signalledRecordReadForTest(error) {}

func (*clientTestHooks) closedHookForTest() {}

func (*clientTestHooks) beforeSubjectsKeptForTest() {}

func (*Client) afterPublishTransportForTest(string, bool) {}

func (*Client) replyWaitBeginsForTest() {}

func (*Client) beforeConfirmedPublishForTest(context.Context) {}

func (*Client) afterInstallForTest(*nats.Conn) {}

func (*Client) beforeFailedReleaseForTest() {}

func (*Client) lifeEndGateForTest() {}

type windowTestHooks struct{}

func (*windowTestHooks) beforeConnectionWaitForTest() {}

func (*windowTestHooks) afterConnectedForTest() {}

func (*windowTestHooks) afterPinCountReadForTest() {}

func (*windowTestHooks) afterRequestSubscribedForTest() {}

func (*windowTestHooks) afterRequestDeadlineSetForTest(time.Time) {}

func (*windowTestHooks) beforeFirstRequestWaitForTest(<-chan *nats.Msg) {}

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

func (*replyPathTestHooks) beforeRefusalAppliedForTest(replyEvent) (held bool) { return false }

type sessionTestHooks struct{}

func (*SessionConsumers) beforeCreateForTest(string) error { return nil }

func (*SessionConsumers) beforeUpdateForTest(string) error { return nil }

func (*SessionConsumers) beforeInfoForTest(string) error { return nil }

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

func (requeueHooks) faulted() bool { return false }

func (requeueHooks) held(context.Context) (held bool, err error) { return false, nil }

type pullTestHooks struct{}

func (*SessionConsumers) pullHooksForTest() pullTestHooks { return pullTestHooks{} }

func (*pullTestHooks) beforeWaitForTest() {}

func (*pullTestHooks) afterFlushForTest(context.Context, error) {}

func (*pullTestHooks) afterDrainBegunForTest() {}

func (*pullTestHooks) beforeNextPullForTest(string) {}

func fixtureConn(*nats.Conn) bool { return false }
