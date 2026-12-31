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

func (*clientTestHooks) requestExpiryForTest(_ time.Time, expired <-chan time.Time) (<-chan time.Time, requestFlushHook) {
	return expired, requestFlushHook{}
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

func (*clientTestHooks) beforeCoreSubscriptionForTest() {}

func (*clientTestHooks) afterCoreSubscriptionForTest(*nats.Subscription) {}

type requeueHooks struct{}

func (*SessionConsumers) requeueHooksNow() requeueHooks { return requeueHooks{} }

func (requeueHooks) faulted() bool { return false }

func (requeueHooks) held(context.Context) (held bool, err error) { return false, nil }

func (requeueHooks) kept(context.Context) error { return nil }

func (requeueHooks) read(*jetstream.ConsumerInfo) {}
