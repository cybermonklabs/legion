package natscallout

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
)

type natsHub struct {
	conn     *nats.Conn
	statuses chan nats.Status
	changed  chan struct{}
	deliver  func(*nats.Msg)
	pending  int
	timeouts atomic.Int32

	mu      sync.Mutex
	subs    map[*natsSub]struct{}
	dropped int
}

func newNATSHub(conn *nats.Conn, pending int, deliver func(*nats.Msg)) *natsHub {
	h := &natsHub{conn: conn, statuses: conn.StatusChanged(), changed: make(chan struct{}, 1), deliver: deliver, pending: pending, subs: make(map[*natsSub]struct{})}
	h.countTimeouts()
	go func() {
		for status := range h.statuses {
			if status == nats.RECONNECTING || status == nats.CONNECTED {
				h.countTimeouts()
			}
			select {
			case h.changed <- struct{}{}:
			default:
			}
		}
	}()
	return h
}

func (h *natsHub) countTimeouts() {
	if errors.Is(h.conn.LastError(), errAuthenticationTimeout) {
		h.timeouts.Add(1)
	} else {
		h.timeouts.Store(0)
	}
}

func (h *natsHub) stop() { h.conn.RemoveStatusListener(h.statuses) }

func (h *natsHub) Changed() <-chan struct{} { return h.changed }

var errAuthenticationTimeout = errors.New("nats: authentication timeout")

// Connection reads the count of reconnects as the epoch. nats.go raises it before it sends the
// subscriptions again, and both before the connection reads as connected. nats-server answers a key that
// its file does not list with an authentication timeout, where no login service answers for that key. A
// hub that was silent gives one too, to the attempt that waited for it, so one alone is no refusal.
func (h *natsHub) Connection() (epoch uint64, connected, keyRefused bool) {
	epoch = h.conn.Stats().Reconnects
	if h.conn.IsConnected() {
		return epoch, true, false
	}
	return epoch, false, errors.Is(h.conn.LastError(), nats.ErrAuthorization) || h.timeouts.Load() > 1
}

const roundTripBound = 10 * time.Second

func (h *natsHub) RoundTrip(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, roundTripBound)
	defer cancel()
	return h.conn.FlushWithContext(ctx)
}

type natsSub struct {
	hub      *natsHub
	sub      *nats.Subscription
	requests chan *nats.Msg
	ended    chan struct{}
	leaving  bool
	dropped  int
}

func (h *natsHub) Subscribe(queue string) (levelSub, error) {
	s := &natsSub{hub: h, requests: make(chan *nats.Msg, h.pending), ended: make(chan struct{})}
	sub, err := h.conn.ChanQueueSubscribe(authSubject, queue, s.requests)
	if err != nil {
		return nil, err
	}
	s.sub = sub
	h.mu.Lock()
	h.subs[s] = struct{}{}
	h.mu.Unlock()
	closed := sync.OnceFunc(func() { close(s.requests) })
	sub.SetClosedHandler(func(string) { closed() })
	go func() {
		defer close(s.ended)
		defer h.forget(s)
		for msg := range s.requests {
			h.deliver(msg)
		}
	}()
	return s, nil
}

func (s *natsSub) Refused() error {
	msg, err := s.sub.NextMsg(0)
	if msg != nil {
		s.hub.deliver(msg)
	}
	if errors.Is(err, nats.ErrPermissionViolation) {
		return err
	}
	return nil
}

func (s *natsSub) Leave() {
	s.hub.countDropped()
	s.hub.mu.Lock()
	s.leaving = true
	s.hub.mu.Unlock()
	if s.hub.conn.IsConnected() && s.sub.Drain() == nil {
		return
	}
	_ = s.sub.Unsubscribe()
}

func (h *natsHub) forget(s *natsSub) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.dropped += s.dropped
	delete(h.subs, s)
}

func (h *natsHub) countDropped() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	total := h.dropped
	for s := range h.subs {
		if dropped, err := s.sub.Dropped(); err == nil {
			s.dropped = dropped
		}
		total += s.dropped
	}
	return total
}

func (h *natsHub) left() []*natsSub {
	h.mu.Lock()
	defer h.mu.Unlock()
	subs := make([]*natsSub, 0, len(h.subs))
	for s := range h.subs {
		subs = append(subs, s)
	}
	return subs
}

func (h *natsHub) awaitLeft(ctx context.Context) error {
	for _, sub := range h.left() {
		h.mu.Lock()
		leaving := sub.leaving
		h.mu.Unlock()
		if !leaving {
			continue
		}
		select {
		case <-sub.ended:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}
