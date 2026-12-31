//go:build testhooks

package bus

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go"
)

func WithReconnectWaitTick(tick func()) ConnectOption {
	return clientOption(func(o *connectOpts) { o.reconnectWaitTick = tick })
}

func WithBeforeRequestFlush(before func()) ConnectOption {
	return clientOption(func(o *connectOpts) { o.beforeRequestFlush = before })
}

func WithBeforeRequestWait(before func(loss <-chan struct{})) ConnectOption {
	return clientOption(func(o *connectOpts) { o.beforeRequestWait = before })
}

func WithBeforeCoreSendFlush(before func()) ConnectOption {
	return clientOption(func(o *connectOpts) { o.beforeCoreSendFlush = before })
}

func WithAfterCoreSendFlush(after func()) ConnectOption {
	return clientOption(func(o *connectOpts) { o.afterCoreSendFlush = after })
}

func WithSignalledRecordRead(read func(found error)) ConnectOption {
	return clientOption(func(o *connectOpts) { o.signalledRecordRead = read })
}

func WithRequestExpiry(expiry func(deadline time.Time) (expired <-chan time.Time, flushSettled func())) ConnectOption {
	return clientOption(func(o *connectOpts) { o.requestExpiry = expiry })
}

func WithClosedHook(hook func()) ConnectOption {
	return clientOption(func(o *connectOpts) { o.closedHook = hook })
}

// SetReplyWaitBegins installs a hook called after a request's confirmed publish and any retry timer arm, before its reply wait blocks.
func SetReplyWaitBegins(t testing.TB, client *Client, begins func()) {
	t.Helper()
	client.replyWaitBegins.Store(&begins)
	t.Cleanup(func() { client.replyWaitBegins.Store(nil) })
}

func BeforeReportEndsLife(conn *nats.Conn, before func()) {
	lifeOf(conn).reportTaken.Store(&before)
}
