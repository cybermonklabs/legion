package natscallout

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
)

type natsHub struct {
	dialled  chan struct{}
	conn     *nats.Conn
	failed   error
	changed  chan struct{}
	refusals chan struct{}
	deliver  func(*nats.Msg)
	pending  int
	clock    clock.Clock

	mu          sync.Mutex
	stopped, up bool
	lost        chan struct{}
	keyRefused  time.Time
	subs        map[*natsSub]struct{}
	dropped     int
}

func newNATSHub(pending int, clk clock.Clock) *natsHub {
	return &natsHub{clock: clk, dialled: make(chan struct{}), changed: make(chan struct{}, 1), refusals: make(chan struct{}, 1), pending: pending, subs: make(map[*natsSub]struct{})}
}

func (h *natsHub) start(dial func() (*nats.Conn, error), deliver func(*nats.Msg)) {
	h.deliver = deliver
	go func() { h.take(dial()) }()
}

// hear keeps a refusal of the key from its arrival until a connection stands: the next address's error
// says nothing of it. nats-server answers a key that its file does not list with an authorization
// violation. Its authentication timeout says that the key came too late to be judged, so it is no refusal.
func (h *natsHub) hear(up bool, err error) {
	h.mu.Lock()
	switch {
	case up && !h.up:
		h.lost = make(chan struct{})
	case !up && h.up:
		close(h.lost)
	}
	h.up = up
	switch {
	case up:
		h.keyRefused = time.Time{}
	case errors.Is(err, nats.ErrAuthorization) && h.keyRefused.IsZero():
		h.keyRefused = h.clock.Now()
	}
	h.mu.Unlock()
	h.wake()
}

func (h *natsHub) take(conn *nats.Conn, err error) {
	if err == nil {
		h.hearRefusals(conn)
	}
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

// hearRefusals puts the hub before the connection's own error handler. nats.go stores the refusal of a
// subscription before it calls that handler, and tells a subscription that reads into a channel nothing.
// Both calls can wait for a whole dial, so none may hold the hub's own lock, which LoginReady takes.
func (h *natsHub) hearRefusals(conn *nats.Conn) {
	own := conn.ErrorHandler()
	conn.SetErrorHandler(func(conn *nats.Conn, sub *nats.Subscription, err error) {
		signal(h.refusals)
		if own != nil {
			own(conn, sub, err)
		}
	})
}

func (h *natsHub) refusedKey() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.keyRefused
}

func (h *natsHub) wake() { signal(h.changed) }

func signal(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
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

// leave has the login loop leave its queue, and returns once every request that the hub had given the
// service is taken up, or after two waits of drainBound for them. A connection that took the place of
// another during it is closed: it carries no queue of this service.
func (h *natsHub) leave(stopLoop func()) {
	before, connected, _ := h.Connection()
	stopLoop()
	h.awaitEnded()
	for _, sub := range h.left() {
		_ = sub.sub.Unsubscribe()
	}
	if connected && h.conn.Stats().Reconnects != before {
		h.conn.Close()
	}
	h.awaitEnded()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.stopped = true
}

func (h *natsHub) close() {
	if h.conn != nil {
		h.conn.Close()
	}
}

func (h *natsHub) Changed() <-chan struct{} { return h.changed }

// Connection reads nats.go's connection only while its callbacks say that it is up. nats.go keeps the
// connection's lock for the whole of each try to connect, 2 seconds where the hub refuses the key, so a
// read between two tries waits for the next one to end.
//
// It reads the count of reconnects as the epoch. nats.go raises it before it sends the subscriptions
// again, and both before the connection reads as connected.
func (h *natsHub) Connection() (epoch uint64, connected bool, keyRefused time.Time) {
	h.mu.Lock()
	up, keyRefused := h.up, h.keyRefused
	h.mu.Unlock()
	if !up {
		return 0, false, keyRefused
	}
	if ended, failed := h.firstTry(); !ended || failed != nil {
		return 0, false, time.Time{}
	}
	epoch = h.conn.Stats().Reconnects
	return epoch, h.conn.IsConnected(), time.Time{}
}

const roundTripBound = 10 * time.Second

// RoundTrip leaves the flush to end by itself where it does not wait for the answer: the flush takes nats.go's
// lock on the connection, which the next dial keeps for seconds.
func (h *natsHub) RoundTrip(ctx context.Context, enough func() bool) error {
	ctx, cancel := context.WithTimeout(ctx, roundTripBound)
	defer cancel()
	h.mu.Lock()
	lost := h.lost
	h.mu.Unlock()
	answered := make(chan struct{})
	go func() {
		if h.conn.FlushWithContext(ctx) == nil {
			close(answered)
		}
	}()
	for {
		select {
		case <-answered:
			return nil
		case <-h.refusals:
			if enough() {
				return nats.ErrPermissionViolation
			}
		case <-lost:
			return nats.ErrConnectionClosed
		case <-ctx.Done():
			return ctx.Err()
		}
	}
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
	// arch: receives id=agent-broker-nats-admission at="Secrets broker"
	// arch: receives id=daemon-broker-nats-admission at="Secrets broker"
	// arch: receives id=dispatch-broker-nats-admission at="Secrets broker"
	// arch: receives id=listener-broker-nats-admission at="Secrets broker"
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

// Leave drains the subscription, and ends it where there is no connection, since nothing is on its way
// then. The drain comes first: nats.go sends a draining subscription on no new connection.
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
	leaving := h.left()
	h.mu.Lock()
	leaving = slices.DeleteFunc(leaving, func(s *natsSub) bool { return !s.leaving })
	h.mu.Unlock()
	return awaitReaders(ctx, leaving)
}

func (h *natsHub) awaitEnded() {
	ctx, cancel := h.clock.WithTimeout(context.Background(), drainBound)
	defer cancel()
	_ = awaitReaders(ctx, h.left())
}

func awaitReaders(ctx context.Context, subs []*natsSub) error {
	for _, sub := range subs {
		select {
		case <-sub.ended:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}
