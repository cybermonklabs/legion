package bus

import (
	"cmp"
	"context"
	"time"

	"github.com/sjawhar/envoy/clock"
)

// WithFallbackWaitUntil supplies an end only where an operation's explicit policy
// is unset. A zero deadline clears only the fallback.
func WithFallbackWaitUntil(end clock.Deadline) ConnectOption {
	return clientOption(func(o *connectOpts) { o.fallbackWaitUntil = end })
}

// WithPublishAcknowledgementWait sets the acknowledgement span independently of
// its clock. Zero clears only the acknowledgement span override.
func WithPublishAcknowledgementWait(wait time.Duration) ConnectOption {
	return clientOption(func(o *connectOpts) { o.publishAcknowledgementWait = wait })
}

func (w setWait) withContext(clk clock.Timeouts, parent context.Context, production time.Duration) (context.Context, context.CancelFunc) {
	if !w.end.IsZero() {
		ctx, cancel := w.end.WithWallDeadline(parent, production)
		shown, _ := clock.WithShownDeadline(ctx)
		return shown, cancel
	}
	return clock.WithShownTimeout(clk, parent, cmp.Or(w.span, production))
}

func (c *Client) effectiveRequestWait() setWait {
	if c == nil {
		return setWait{}
	}
	if c.requestWait != (setWait{}) {
		return c.requestWait
	}
	return setWait{end: c.fallbackWaitUntil}
}

func (c *Client) effectiveBucketWait() setWait {
	if c == nil {
		return setWait{}
	}
	if c.bucketReadTimeout.span > 0 || !c.bucketReadTimeout.end.IsZero() {
		return c.bucketReadTimeout
	}
	return setWait{end: c.fallbackWaitUntil}
}

func (c *Client) effectiveStartWait() setWait {
	if c == nil {
		return setWait{}
	}
	if c.startGuard.span > 0 || !c.startGuard.end.IsZero() {
		return c.startGuard
	}
	return setWait{end: c.fallbackWaitUntil}
}

func (c *Client) effectiveJetStreamWait() setWait {
	if c != nil && c.jetStreamDefaultTimeout > 0 {
		return setWait{span: c.jetStreamDefaultTimeout}
	}
	return c.effectiveRequestWait()
}

func (c *Client) effectivePublishAcknowledgementWait() setWait {
	if c == nil {
		return setWait{}
	}
	if c.publishAcknowledgementWait != 0 {
		return setWait{span: c.publishAcknowledgementWait}
	}
	return setWait{end: c.fallbackWaitUntil}
}

func (c *Client) publishContext(parent context.Context) (context.Context, context.CancelFunc) {
	wait := setWait{end: c.fallbackWaitUntil}
	clk := c.ownPublishBoundClock()
	ctx, cancel := wait.withContext(clk, parent, publishBound)
	if wait.end.IsZero() || clk == clock.Real() {
		return ctx, cancel
	}
	product, release := clock.WithShownTimeout(clk, ctx, publishBound)
	return product, func() { release(); cancel() }
}

type selectedPublishAcknowledgementKey struct{}

func (c *Client) publishAcknowledgementContext(parent context.Context) (context.Context, context.CancelFunc) {
	if !c.effectiveRequestWait().end.IsZero() {
		parent = context.WithValue(parent, selectedPublishAcknowledgementKey{}, true)
	}
	wait := c.effectivePublishAcknowledgementWait()
	if wait.end.IsZero() {
		return c.publishAcknowledgementClock.WithTimeout(parent, cmp.Or(wait.span, publishBound))
	}
	ctx, cancel := wait.withContext(c.publishAcknowledgementClock, parent, publishBound)
	if !c.customAcknowledgementClock() {
		return ctx, cancel
	}
	product, release := c.publishAcknowledgementClock.WithTimeout(ctx, publishBound)
	return product, func() { release(); cancel() }
}
