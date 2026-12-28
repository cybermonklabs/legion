package natscallout

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
)

type natsHub struct {
	dialled chan struct{}
	conn    *nats.Conn
	failed  error
	changed chan struct{}
	deliver func(*nats.Msg)
	pending int

	mu             sync.Mutex
	stopped        bool
	up, keyRefused bool
	subs           map[*natsSub]struct{}
	dropped        int
}

func newNATSHub(pending int) *natsHub {
	return &natsHub{dialled: make(chan struct{}), changed: make(chan struct{}, 1), pending: pending, subs: make(map[*natsSub]struct{})}
}

func (h *natsHub) start(dial func() (*nats.Conn, error), deliver func(*nats.Msg)) {
	h.deliver = deliver
	go func() { h.take(dial()) }()
}

func (h *natsHub) follow(o *nats.Options) error {
	down := func(then nats.ConnErrHandler) nats.ConnErrHandler {
		return func(conn *nats.Conn, err error) {
			h.hear(false, errors.Is(err, nats.ErrAuthorization))
			if then != nil {
				then(conn, err)
			}
		}
	}
	up := func(then nats.ConnHandler) nats.ConnHandler {
		return func(conn *nats.Conn) {
			h.hear(true, false)
			if then != nil {
				then(conn)
			}
		}
	}
	o.DisconnectedErrCB, o.ReconnectErrCB = down(o.DisconnectedErrCB), down(o.ReconnectErrCB)
	o.ConnectedCB, o.ReconnectedCB = up(o.ConnectedCB), up(o.ReconnectedCB)
	return nil
}

func (h *natsHub) hear(up, keyRefused bool) {
	h.mu.Lock()
	h.up, h.keyRefused = up, keyRefused
	h.mu.Unlock()
	h.wake()
}

func (h *natsHub) take(conn *nats.Conn, err error) {
	h.mu.Lock()
	stopped := h.stopped
	if !stopped {
		h.conn, h.failed = conn, err
	}
	h.mu.Unlock()
	if stopped {
		if err == nil {
			conn.Close()
		}
		return
	}
	close(h.dialled)
	h.wake()
}

func (h *natsHub) wake() {
	select {
	case h.changed <- struct{}{}:
	default:
	}
}

func (h *natsHub) firstTry() (ended bool, failed error) {
	select {
	case <-h.dialled:
		return true, h.failed
	default:
		return false, nil
	}
}

func (h *natsHub) stop() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.stopped = true
}

func (h *natsHub) Changed() <-chan struct{} { return h.changed }

// Connection reads nats.go's connection only while its callbacks say that it is up. nats.go keeps the
// connection's lock for the whole of each try to connect, 2 seconds where the hub refuses the key, so a
// read between two tries waits for the next one to end.
//
// It reads the count of reconnects as the epoch. nats.go raises it before it sends the subscriptions
// again, and both before the connection reads as connected. nats-server answers a key that its file does
// not list with an authorization violation. Its authentication timeout says that the key came too late to
// be judged, so it is no refusal.
func (h *natsHub) Connection() (epoch uint64, connected, keyRefused bool) {
	h.mu.Lock()
	up, keyRefused := h.up, h.keyRefused
	h.mu.Unlock()
	if !up {
		return 0, false, keyRefused
	}
	if ended, failed := h.firstTry(); !ended || failed != nil {
		return 0, false, false
	}
	epoch = h.conn.Stats().Reconnects
	return epoch, h.conn.IsConnected(), false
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

// Leave drains the subscription. nats.go sends a draining one on no new connection, and drains one
// that it has sent again already. Without a connection nothing is on its way, so it ends at once.
func (s *natsSub) Leave() {
	s.hub.countDropped()
	s.hub.mu.Lock()
	s.leaving = true
	s.hub.mu.Unlock()
	if s.sub.Drain() == nil && s.hub.conn.IsConnected() {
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
