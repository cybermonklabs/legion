package bus

import (
	"context"
	"errors"
	"sync"

	"github.com/nats-io/nats.go"
)

type heardErrors struct {
	mu     sync.Mutex
	newest *heardError
}

type heardError struct {
	conn     *nats.Conn
	err      error
	followed chan struct{}
	next     *heardError
}

func (h *heardErrors) mark() *heardError {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.newest == nil {
		h.newest = &heardError{followed: make(chan struct{})}
	}
	return h.newest
}

func (h *heardErrors) hear(conn *nats.Conn, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	heard := &heardError{conn: conn, err: err, followed: make(chan struct{})}
	if last := h.newest; last != nil {
		last.next = heard
		close(last.followed)
	}
	h.newest = heard
}

func (heard *heardError) following(ctx context.Context, conn *nats.Conn) (*heardError, error) {
	for {
		select {
		case <-heard.followed:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if heard = heard.next; heard.conn == conn {
			return heard, nil
		}
	}
}

func (mark *heardError) refusalBetween(ctx context.Context, conn *nats.Conn, before, after error, refuses func(error) bool) (refusal error, last *heardError, unheard error) {
	for last = mark; ; {
		if last, unheard = last.following(ctx, conn); unheard != nil {
			return nil, nil, unheard
		}
		switch {
		case last.err == nil, SameError(last.err, before):
			refusal = nil
		case refuses(last.err):
			refusal = last.err
		}
		if SameError(last.err, after) {
			return refusal, last, nil
		}
	}
}

func (c *Client) markErrors(conn *nats.Conn) *heardError {
	if c == nil {
		c = clientOwning(conn)
	}
	if c == nil {
		return nil
	}
	return c.heard.mark()
}

func endsAtRefusal(ctx context.Context, conn *nats.Conn, mark *heardError, subject string, sent error) (context.Context, context.CancelFunc) {
	var unexplained *unexplainedError
	if mark == nil || !errors.As(sent, &unexplained) {
		return ctx, func() {}
	}
	waiting, cancel := context.WithCancelCause(ctx)
	refuses := func(err error) bool { return publishDenial(err, subject) != nil }
	go func() {
		refusal, last, unheard := mark.refusalBetween(waiting, conn, unexplained.before, unexplained.after, refuses)
		for refusal == nil && unheard == nil {
			if last, unheard = last.following(waiting, conn); unheard == nil && refuses(last.err) {
				refusal = last.err
			}
		}
		if refusal != nil {
			cancel(deniedPublishError(subject, refusal))
		}
	}()
	return waiting, func() { cancel(nil) }
}

func refusalThatEnded(ctx context.Context) error {
	if cause := context.Cause(ctx); errors.Is(cause, ErrPublishDenied) {
		return cause
	}
	return nil
}

func (mark *heardError) subscriptionRefusal(ctx context.Context, conn *nats.Conn, before error, reconnects uint64, own func(subscriptionRefusalText) bool) (refusal, unheard error) {
	after := observe(conn)
	if !after.connected || after.reconnects != reconnects {
		return nil, nats.ErrConnectionClosed
	}
	if after.lastError == nil || SameError(after.lastError, before) {
		return nil, nil
	}
	refuses := func(err error) bool {
		refused, ok := readSubscriptionRefusal(err)
		return ok && own(refused) || errors.Is(err, nats.ErrMaxSubscriptionsExceeded)
	}
	if refuses(after.lastError) {
		return after.lastError, nil
	}
	refusal, _, unheard = mark.refusalBetween(ctx, conn, before, after.lastError, refuses)
	return refusal, unheard
}
