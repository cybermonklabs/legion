package bus

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
)

type heardErrors struct {
	mu      sync.Mutex
	last    time.Time
	handled map[*nats.Conn]handledErrors
	watches map[*errorWatch]struct{}
}

type handledErrors struct {
	refusals   []orderedRefusal
	begun      bool
	reconnects uint64
	events     uint64
}

type heardError struct {
	conn *nats.Conn
	err  error
}

type errorWatch struct {
	errors     *heardErrors
	conn       *nats.Conn
	before     error
	reconnects uint64
	behind     bool
	from       time.Time
	keeps      bool
	heard      []heardError
	more       chan struct{}
	seen       uint64
	hearer     *refusalHearer
}

func (h *heardErrors) nextLocked() time.Time {
	at := time.Now()
	if !at.After(h.last) {
		at = h.last.Add(1)
	}
	h.last = at
	return at
}

func (h *heardErrors) handledLocked(conn *nats.Conn, change func(*handledErrors)) {
	handled := h.handled[conn]
	change(&handled)
	handled.events++
	if h.handled == nil {
		h.handled = make(map[*nats.Conn]handledErrors)
	}
	h.handled[conn] = handled
}

func (h *heardErrors) hear(conn *nats.Conn, err error) (at time.Time) {
	refusal, reconnects := errors.Is(err, nats.ErrPermissionViolation), reconnectsOf(conn)
	newest := refusal && SameError(err, conn.LastError())
	h.mu.Lock()
	defer h.mu.Unlock()
	if newest {
		h.handledLocked(conn, func(handled *handledErrors) { handled.reconnects = max(handled.reconnects, reconnects) })
		h.catchUpLocked(conn)
	}
	at = h.nextLocked()
	h.handledLocked(conn, func(handled *handledErrors) {
		if refusal {
			handled.refusals = keepRefusal(handled.refusals, err, at)
		}
	})
	for watch := range h.watches {
		behind := watch.conn == conn && watch.behind
		switch {
		case behind && watch.before != nil && SameError(err, watch.before):
			watch.caughtUpLocked()
		case !behind && watch.keeps:
			watch.heard = append(watch.heard, heardError{conn: conn, err: err})
			close(watch.more)
			watch.more = make(chan struct{})
		}
		watch.decideLocked()
	}
	return at
}

func (h *heardErrors) attempted(conn *nats.Conn, err error) {
	dialled, reconnects := !errors.As(err, new(dialError)), uint64(0)
	if dialled {
		reconnects = reconnectsOf(conn)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.handledLocked(conn, func(handled *handledErrors) {
		if dialled && handled.begun {
			handled.reconnects = min(handled.reconnects+1, reconnects)
		}
		handled.begun = true
	})
	if err == nil {
		h.catchUpLocked(conn)
	}
}

func (h *heardErrors) catchUpLocked(conn *nats.Conn) {
	reconnects := h.handled[conn].reconnects
	for watch := range h.watches {
		if watch.conn == conn && watch.behind && watch.before == nil && reconnects >= watch.reconnects {
			watch.caughtUpLocked()
		}
	}
}

func (h *heardErrors) forget(conn *nats.Conn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.handled, conn)
}

func (h *heardErrors) watch(conn *nats.Conn) *errorWatch {
	return h.begin(conn, true)
}

func (h *heardErrors) place(conn *nats.Conn) *errorWatch {
	return h.begin(conn, false)
}

func (h *heardErrors) begin(conn *nats.Conn, keeps bool) *errorWatch {
	for {
		watch := h.read(conn)
		watch.keeps = keeps
		if h.open(watch) {
			return watch
		}
	}
}

func (h *heardErrors) read(conn *nats.Conn) *errorWatch {
	h.mu.Lock()
	seen := h.handled[conn].events
	h.mu.Unlock()
	watch := &errorWatch{errors: h, conn: conn, seen: seen, before: conn.LastError(), more: make(chan struct{})}
	reconnects := reconnectsOf(conn)
	if conn != nil && !conn.IsConnected() {
		reconnects++
	}
	watch.reconnects = max(reconnects, reconnectsOf(conn))
	return watch
}

func (h *heardErrors) open(watch *errorWatch) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	handled := h.handled[watch.conn]
	if handled.events != watch.seen {
		return false
	}
	watch.from = h.nextLocked()
	switch {
	case watch.before == nil:
		watch.behind = handled.reconnects < watch.reconnects
	case errors.Is(watch.before, nats.ErrPermissionViolation):
		watch.behind = len(handled.refusals) == 0 || !SameError(handled.refusals[len(handled.refusals)-1].err, watch.before)
	}
	if h.watches == nil {
		h.watches = make(map[*errorWatch]struct{})
	}
	h.watches[watch] = struct{}{}
	return true
}

func (w *errorWatch) caughtUpLocked() {
	w.behind, w.from = false, w.errors.nextLocked()
}

func (w *errorWatch) knownLocked() bool {
	return !w.behind && (w.before == nil || errors.Is(w.before, nats.ErrPermissionViolation))
}

func (w *errorWatch) stop() {
	if w == nil {
		return
	}
	w.errors.mu.Lock()
	defer w.errors.mu.Unlock()
	delete(w.errors.watches, w)
}

func (w *errorWatch) refusalsFrom() (from time.Time, known bool) {
	w.errors.mu.Lock()
	defer w.errors.mu.Unlock()
	return w.from, w.knownLocked()
}

func (w *errorWatch) find(conn *nats.Conn, matches func(error) bool) (found error, more <-chan struct{}) {
	w.errors.mu.Lock()
	defer w.errors.mu.Unlock()
	at := slices.IndexFunc(w.heard, func(heard heardError) bool { return heard.conn == conn && matches(heard.err) })
	if at < 0 {
		return nil, w.more
	}
	return w.heard[at].err, w.more
}

func (w *errorWatch) refused(conn *nats.Conn, own func(subscriptionRefusalText) bool) error {
	refusal, _ := w.find(conn, func(err error) bool {
		refused, ok := readSubscriptionRefusal(err)
		return ok && own(refused)
	})
	return refusal
}

func (w *errorWatch) await(ctx context.Context, conn *nats.Conn, err error) error {
	for {
		found, more := w.find(conn, func(heard error) bool { return SameError(heard, err) })
		if found != nil {
			return nil
		}
		select {
		case <-more:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func refusesSubscription(own func(subscriptionRefusalText) bool) func(error) bool {
	return func(err error) bool {
		refused, ok := readSubscriptionRefusal(err)
		return ok && own(refused) || errors.Is(err, nats.ErrMaxSubscriptionsExceeded)
	}
}

func (w *errorWatch) subscriptionRefusal(ctx context.Context, conn *nats.Conn, reconnects uint64, own func(subscriptionRefusalText) bool) error {
	after := observe(conn)
	if !after.connected || after.reconnects != reconnects {
		return nats.ErrConnectionClosed
	}
	last, before := after.lastError, w.before
	if conn != w.conn {
		before = nil
	}
	changed := !SameError(last, before)
	shared := errors.Is(last, nats.ErrSlowConsumer) || errors.Is(last, nats.ErrMaxSubscriptionsExceeded) || errors.Is(last, nats.ErrBadHeaderMsg)
	refuses := refusesSubscription(own)
	switch {
	case !changed && !shared:
		return nil
	case changed && refuses(last):
		return last
	case changed && (shared || errors.Is(last, nats.ErrPermissionViolation)):
		if err := w.await(ctx, conn, last); err != nil {
			return err
		}
	}
	refusal, _ := w.find(conn, refuses)
	return refusal
}
