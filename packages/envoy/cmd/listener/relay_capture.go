package main

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
)

const (
	relayCaptureDepth  = 64
	relayCaptureBytes  = 64 << 20
	relayCaptureQueue  = 1 << 16
	relayCaptureMaxAge = bus.SessionConsumerAckWait
	relayHeldWait      = 250 * time.Millisecond
	relayHeldPoll      = 10 * time.Millisecond
	relayAdoptMargin   = 5 * time.Second
)

// relayCapture holds what the server delivers on the relay inbox of the lease's lineage, the
// inbox each holder of the lease pulls every session consumer of this machine on: the token of the
// lease record's relay_inbox (leaseStatus.RelayInbox), as
// <connection's inbox prefix>.<token>.<consumer>, below which each pull request replies on a
// subject of its own (bus.PullInbox). It subscribes below the inbox of each consumer of a
// session that the registry places on this machine, on the pod that holds the lease and on its
// standby alike, and keeps for each the copies of the last relayCaptureDepth deliveries, none older
// than the consumers' ack wait, at most relayCaptureBytes of them in all.
//
// A pull request that a lost holder left on a consumer takes the consumer's messages until it
// expires (bus.SessionConsumers.PullExpires): the server delivers each on the lineage's inbox, the
// lost holder's connection takes it, and so do the capture and the relay of the next holder that
// pulls on the same inbox. A relay start of a consumer whose waiting requests can only be the
// lineage's (adoption) restarts it keeping them (bus.RestartAdopting), and seeds its pull with the
// copies of what they took before the pull's subscription: a take-over then writes no consumer.
// Only the consumers of this machine's sessions are subscribed, so a request that a relay of a
// session that moved away left takes nothing once the move is read.
type relayCapture struct {
	consumers *bus.SessionConsumers
	prefix    string
	clock     clock.Clock
	logger    *logging.Logger
	copies    chan *nats.Msg
	drains    chan chan struct{}

	mu        sync.Mutex
	token     string
	since     time.Time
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
		copies:    make(chan *nats.Msg, relayCaptureQueue),
		drains:    make(chan chan struct{}),
		wanted:    map[string]bool{},
		held:      map[string]*capturedConsumer{},
	}
}

func (c *relayCapture) run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case msg := <-c.copies:
			c.record(msg)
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
			c.record(msg)
		default:
			return
		}
	}
}

// drain returns once every copy that had reached the capture's channel when it was called is held.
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
	for len(held.copies) > 0 && (len(held.copies) >= relayCaptureDepth || c.bytes+size > relayCaptureBytes) {
		c.dropFirstLocked(held)
	}
	if c.bytes+size > relayCaptureBytes {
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

// trim drops every copy older than the consumers' ack wait, and subscribes again each consumer
// whose subscription closed with its connection.
func (c *relayCapture) trim() {
	now := c.clock.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	for consumer, held := range c.held {
		c.trimLocked(held, now)
		if held.sub == nil || !held.sub.IsValid() {
			c.subscribeLocked(consumer, now)
		}
	}
}

// follow has the capture take token as the lineage's relay inbox, from since on. A token that
// differs from the one it holds ends every subscription and drops every copy before it subscribes
// on the new one; an empty token changes nothing, as a pod that reads no record keeps the last.
func (c *relayCapture) follow(token string, since time.Time) {
	if token == "" {
		return
	}
	now := c.clock.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if token == c.token {
		c.since = since
		return
	}
	for consumer, held := range c.held {
		if held.sub != nil {
			_ = held.sub.Unsubscribe()
		}
		delete(c.held, consumer)
	}
	c.bytes = 0
	c.token, c.since = token, since
	for consumer := range c.wanted {
		c.subscribeLocked(consumer, now)
	}
}

// want has the capture subscribe to consumer's inbox, or end its subscription and drop its copies.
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

func (c *relayCapture) wants() map[string]bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	wanted := make(map[string]bool, len(c.wanted))
	for consumer := range c.wanted {
		wanted[consumer] = true
	}
	return wanted
}

// close ends every subscription and drops every copy, and the capture subscribes no more: the
// listener stops, and the next holder's capture keeps the requests its relays left.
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
	sub, err := c.consumers.SubscribeCopies(c.subjectLocked(consumer)+".*", c.copies)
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

// inbox is the subject a relay of consumer pulls on, "" while the capture follows no lineage. It
// says too whether every pull request that can wait on consumer names it (adoption): the lineage
// began no later than before, and the capture has held its subscription to it since no later than
// before, so each request of a holder before the lineage, or of a relay of the session on another
// machine, has expired.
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
	adopt = !c.since.IsZero() && !c.since.After(before) && held != nil && held.sub != nil && held.sub.IsValid() && !held.since.After(before)
	return c.subjectLocked(consumer), adopt
}

// copiesOf answers the copies of consumer's pending deliveries, in order, and whether it holds one
// of each: one of each consumer sequence of pending, of stream sequences that rise from above its
// floor to its last. A copy still on its way to the capture is waited for up to relayHeldWait, past
// the last sequence the capture holds.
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
	next, stream := pending.FloorConsumer+1, pending.FloorStream
	for _, copied := range held.copies {
		if next > pending.LastConsumer {
			break
		}
		if copied.sequence < next {
			continue
		}
		if copied.sequence > next || copied.stream <= stream {
			return nil, false, false
		}
		copies = append(copies, copied.msg)
		next, stream = next+1, copied.stream
	}
	if next > pending.LastConsumer && stream == pending.LastStream {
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
