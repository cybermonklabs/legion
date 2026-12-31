package bus

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
)

const heardErrorsKept = 256

type heardErrors struct {
	mu             sync.Mutex
	oldest, newest *heardError
	kept           int
}

type heardError struct {
	conn     *nats.Conn
	err      error
	at       time.Time
	followed chan struct{}
	next     *heardError
}

func (h *heardErrors) mark() *heardError {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.newestLocked()
}

func (h *heardErrors) newestLocked() *heardError {
	if h.newest == nil {
		h.newest = &heardError{followed: make(chan struct{})}
		h.oldest = h.newest
	}
	return h.newest
}

func (h *heardErrors) hear(conn *nats.Conn, err error) (at time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	last := h.newestLocked()
	heard := &heardError{conn: conn, err: err, at: time.Now(), followed: make(chan struct{})}
	last.next = heard
	close(last.followed)
	h.newest = heard
	if h.kept++; h.kept > heardErrorsKept {
		h.oldest, h.kept = h.oldest.next, heardErrorsKept
	}
	return heard.at
}

type sendMark struct {
	conn      *nats.Conn
	at        time.Time
	lastError error
	oldest    *heardError
}

func (h *heardErrors) markSend(conn *nats.Conn) *sendMark {
	lastError := conn.LastError()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.newestLocked()
	return &sendMark{conn: conn, at: time.Now(), lastError: lastError, oldest: h.oldest}
}

// refusalsFrom is the time from which the client heard this send's own refusals. It is not known
// while the client has yet to handle the connection's last error from before the send: until then,
// each refusal that it handles is older than the send.
func (sent *sendMark) refusalsFrom() (from time.Time, known bool) {
	if sent.lastError == nil {
		return sent.at, true
	}
	heardOnly, end := context.WithCancel(context.Background())
	end()
	_, handled, unheard := sent.oldest.refusalBetween(heardOnly, sent.conn, nil, sent.lastError, func(error) bool { return false })
	if unheard != nil {
		return time.Time{}, false
	}
	if next := handled.at.Add(1); next.After(sent.at) {
		return next, true
	}
	return sent.at, true
}

func (heard *heardError) following(ctx context.Context, conn *nats.Conn) (*heardError, error) {
	for {
		select {
		case <-heard.followed:
		default:
			select {
			case <-heard.followed:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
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
