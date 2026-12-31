package main

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
)

const (
	relayCaptureDepth      = 64
	relayCaptureBytes      = 64 << 20
	relayCaptureQueueBytes = 16 << 20
	relayCaptureHeldBytes  = relayCaptureBytes - relayCaptureQueueBytes
	relayCaptureQueueDepth = 1 << 16
	relayCaptureMaxAge     = bus.SessionConsumerAckWait
	relayHeldWait          = 250 * time.Millisecond
	relayHeldPoll          = 10 * time.Millisecond
	relayAdoptMargin       = 5 * time.Second
)

type relayCapture struct {
	consumers *bus.SessionConsumers
	prefix    string
	clock     clock.Clock
	logger    *logging.Logger
	copies    chan *nats.Msg
	queued    atomic.Int64
	drops     atomic.Int64
	droppedAt atomic.Int64
	drains    chan chan struct{}

	mu        sync.Mutex
	token     string
	wanted    map[string]bool
	held      map[string]*capturedConsumer
	bytes     int
	refusedAt time.Time
	closed    bool
}

type capturedConsumer struct {
	sub    *nats.Subscription
	since  time.Time
	copies []capturedCopy
	bytes  int
	last   uint64
	paused bool
}

type capturedCopy struct {
	msg      *nats.Msg
	sequence uint64
	stream   uint64
	size     int
	at       time.Time
}

func newRelayCapture(consumers *bus.SessionConsumers, prefix string, clk clock.Clock, logger *logging.Logger) *relayCapture {
	return &relayCapture{
		consumers: consumers,
		prefix:    prefix,
		clock:     clk,
		logger:    logger,
		copies:    make(chan *nats.Msg, relayCaptureQueueDepth),
		drains:    make(chan chan struct{}),
		wanted:    map[string]bool{},
		held:      map[string]*capturedConsumer{},
	}
}

func (c *relayCapture) offer(msg *nats.Msg) {
	size := int64(msg.Size())
	if c.queued.Add(size) <= relayCaptureQueueBytes {
		select {
		case c.copies <- msg:
			return
		default:
		}
	}
	c.queued.Add(-size)
	c.dropped(msg)
}

func (c *relayCapture) dropped(msg *nats.Msg) {
	drops := c.drops.Add(1)
	now, last := c.clock.Now().UnixNano(), c.droppedAt.Load()
	if (last != 0 && now-last < int64(time.Minute)) || !c.droppedAt.CompareAndSwap(last, now) {
		return
	}
	c.logger.Warn("relay capture dropped a copy of a relay delivery, as its queue was full; a take-over makes that consumer's relay restart as for a request it cannot reach",
		slog.String("subject", msg.Subject), slog.Int64("dropped_total", drops))
}

func (c *relayCapture) take(msg *nats.Msg) {
	c.queued.Add(-int64(msg.Size()))
	c.record(msg)
}

func (c *relayCapture) run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case msg := <-c.copies:
			c.take(msg)
		case drained := <-c.drains:
			c.drainCopies()
			close(drained)
		}
	}
}

func (c *relayCapture) drainCopies() {
	for {
		select {
		case msg := <-c.copies:
			c.take(msg)
		default:
			return
		}
	}
}

func (c *relayCapture) drain(ctx context.Context) bool {
	drained := make(chan struct{})
	select {
	case c.drains <- drained:
	case <-ctx.Done():
		return false
	}
	select {
	case <-drained:
		return true
	case <-ctx.Done():
		return false
	}
}

func (c *relayCapture) subjectLocked(consumer string) string {
	return c.prefix + "." + c.token + "." + consumer
}

func (c *relayCapture) record(msg *nats.Msg) {
	if msg.Reply == "" {
		return
	}
	meta, err := msg.Metadata()
	if err != nil {
		return
	}
	now := c.clock.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	held := c.held[meta.Consumer]
	if held == nil || held.sub == nil || msg.Sub != held.sub {
		return
	}
	c.trimLocked(held, now)
	if meta.Sequence.Consumer <= held.last {
		for len(held.copies) > 0 {
			c.dropFirstLocked(held)
		}
	}
	held.last = meta.Sequence.Consumer
	size := msg.Size()
	for len(held.copies) > 0 && (len(held.copies) >= relayCaptureDepth || c.bytes+size > relayCaptureHeldBytes) {
		c.dropFirstLocked(held)
	}
	if c.bytes+size > relayCaptureHeldBytes {
		return
	}
	held.copies = append(held.copies, capturedCopy{msg: msg, sequence: meta.Sequence.Consumer, stream: meta.Sequence.Stream, size: size, at: now})
	held.bytes += size
	c.bytes += size
}

func (c *relayCapture) dropFirstLocked(held *capturedConsumer) {
	first := held.copies[0]
	held.copies[0] = capturedCopy{}
	held.copies = held.copies[1:]
	held.bytes -= first.size
	c.bytes -= first.size
}

func (c *relayCapture) trimLocked(held *capturedConsumer, now time.Time) {
	for len(held.copies) > 0 && now.Sub(held.copies[0].at) > relayCaptureMaxAge {
		c.dropFirstLocked(held)
	}
}

func (c *relayCapture) trim() {
	now := c.clock.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	for consumer, held := range c.held {
		c.trimLocked(held, now)
		if !held.paused && (held.sub == nil || !held.sub.IsValid()) {
			c.subscribeLocked(consumer, now)
		}
	}
}

func (c *relayCapture) follow(token string) {
	now := c.clock.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if token == c.token {
		return
	}
	for consumer, held := range c.held {
		if held.sub != nil {
			_ = held.sub.Unsubscribe()
		}
		delete(c.held, consumer)
	}
	c.bytes = 0
	c.token = token
	for consumer := range c.wanted {
		c.subscribeLocked(consumer, now)
	}
}

func (c *relayCapture) want(consumer string, wanted bool) {
	now := c.clock.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if wanted == c.wanted[consumer] {
		return
	}
	if !wanted {
		delete(c.wanted, consumer)
		if held := c.held[consumer]; held != nil {
			if held.sub != nil {
				_ = held.sub.Unsubscribe()
			}
			for len(held.copies) > 0 {
				c.dropFirstLocked(held)
			}
			delete(c.held, consumer)
		}
		return
	}
	c.wanted[consumer] = true
	c.subscribeLocked(consumer, now)
}

func (c *relayCapture) pause(consumer string) (resume func()) {
	if c == nil {
		return func() {}
	}
	c.mu.Lock()
	held := c.held[consumer]
	if held == nil || held.paused {
		c.mu.Unlock()
		return func() {}
	}
	held.paused = true
	if held.sub != nil {
		_ = held.sub.Unsubscribe()
		held.sub = nil
	}
	for len(held.copies) > 0 {
		c.dropFirstLocked(held)
	}
	c.mu.Unlock()
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.held[consumer] != held {
			return
		}
		held.paused = false
		if c.wanted[consumer] {
			c.subscribeLocked(consumer, c.clock.Now())
		}
	}
}

func (c *relayCapture) wants() map[string]bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	wanted := make(map[string]bool, len(c.wanted))
	for consumer := range c.wanted {
		wanted[consumer] = true
	}
	return wanted
}

func (c *relayCapture) close() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	for consumer, held := range c.held {
		if held.sub != nil {
			_ = held.sub.Unsubscribe()
		}
		delete(c.held, consumer)
	}
	c.bytes = 0
}

func (c *relayCapture) subscribeLocked(consumer string, now time.Time) {
	if c.token == "" || c.closed {
		return
	}
	held := c.held[consumer]
	if held == nil {
		held = &capturedConsumer{}
		c.held[consumer] = held
	}
	sub, err := c.consumers.SubscribeCopies(c.subjectLocked(consumer)+".*", c.offer)
	if err != nil {
		held.sub = nil
		if now.Sub(c.refusedAt) >= time.Minute {
			c.refusedAt = now
			c.logger.Warn("relay capture could not subscribe to a session consumer's relay inbox; a take-over makes that consumer's relay restart as for a request it cannot reach",
				slog.String("consumer", consumer), slog.String("error", err.Error()))
		}
		return
	}
	held.sub, held.since = sub, now
	for len(held.copies) > 0 {
		c.dropFirstLocked(held)
	}
}

func (c *relayCapture) inbox(consumer string, before time.Time) (subject string, adopt bool) {
	if c == nil {
		return "", false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token == "" {
		return "", false
	}
	held := c.held[consumer]
	adopt = held != nil && held.sub != nil && held.sub.IsValid() && !held.since.After(before)
	return c.subjectLocked(consumer), adopt
}

func (c *relayCapture) copiesOf(ctx context.Context, consumer string, pending bus.PendingDeliveries) ([]*nats.Msg, bool) {
	waitCtx, cancel := context.WithTimeout(ctx, relayHeldWait)
	defer cancel()
	for {
		if !c.drain(waitCtx) {
			return nil, false
		}
		copies, complete, coming := c.copiesHeld(consumer, pending)
		if complete || !coming {
			return copies, complete
		}
		select {
		case <-waitCtx.Done():
			return nil, false
		case <-time.After(relayHeldPoll):
		}
	}
}

func (c *relayCapture) copiesHeld(consumer string, pending bus.PendingDeliveries) (copies []*nats.Msg, complete, coming bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	held := c.held[consumer]
	if held == nil || held.sub == nil {
		return nil, false, false
	}
	c.trimLocked(held, c.clock.Now())
	next, stream := pending.FloorConsumer+1, pending.FloorStream
	first := map[uint64]int{}
	for _, copied := range held.copies {
		if next > pending.LastConsumer {
			break
		}
		if copied.sequence < next {
			continue
		}
		if copied.sequence > next {
			return nil, false, false
		}
		if at, again := first[copied.stream]; again {
			copies[at] = copied.msg
		} else if copied.stream > stream {
			first[copied.stream], stream = len(copies), copied.stream
			copies = append(copies, copied.msg)
		} else {
			return nil, false, false
		}
		next++
	}
	if next > pending.LastConsumer && stream <= pending.LastStream && uint64(len(copies)) == pending.Messages {
		return copies, true, false
	}
	if next > pending.LastConsumer {
		return nil, false, false
	}
	return nil, false, held.last < pending.LastConsumer
}

func relayInboxPrefix(inbox string) string {
	if dot := strings.LastIndexByte(inbox, '.'); dot > 0 {
		return inbox[:dot]
	}
	return nats.InboxPrefix[:len(nats.InboxPrefix)-1]
}
