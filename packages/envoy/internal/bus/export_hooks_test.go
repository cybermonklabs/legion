//go:build testhooks

package bus

import "time"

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
