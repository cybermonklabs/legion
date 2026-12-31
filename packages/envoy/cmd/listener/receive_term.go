package main

import (
	"cmp"
	"context"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
)

type receiveTerm struct {
	receiver      *durableReceiver
	subject       string
	sub           *nats.Subscription
	conn          *nats.Conn
	bindCtx       context.Context
	rebinding     *bindAcquisition
	stopObserving func()

	judgedOn         *nats.Conn
	judgedReconnects uint64
	moveTried        time.Time
	leave            chan struct{}
	leaveOnce        sync.Once

	queue       chan *nats.Msg
	handling    context.Context
	cancel      context.CancelCauseFunc
	closing     chan struct{}
	closingOnce sync.Once
	handled     chan struct{}
	stopped     chan struct{}
	logger      *logging.Logger
	hold        time.Duration
	leaseTerm   uint64

	mu            sync.Mutex
	closed        bool
	holding       bool
	held          []*nats.Msg
	unsettled     map[*nats.Msg]struct{}
	moving        bool
	moved         map[noteKey]notedMessage
	handedBack    map[uint64]int
	handBackDelay time.Duration
	naked         int
	renaked       int
	dropped       int
}

type noteKey struct {
	sequence uint64
	storedAt int64
}

type notedMessage struct {
	answered bool
	answer   durableReplyKind
}

func (t *receiveTerm) intake(m *nats.Msg) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.settlesCopy(m) || t.closed {
		return
	}
	if t.handedBack != nil {
		t.handBackLocked(m)
		return
	}
	select {
	case t.queue <- m:
		t.unsettled[m] = struct{}{}
		if t.moving {
			t.note(m)
		}
	default:
		t.logger.Warn("durable message dropped: the local queue is full", slog.Int("capacity", cap(t.queue)))
	}
}

// noteInHand records what this pod has in hand as its durable moves, until the caller calls done. On
// a move NATS sends each unacknowledged message again at once, and the message in hand settles its
// copy too (settlesCopy). sentAgain takes a message out of the record when NATS has to send it once
// more: it was given back, or its handler ended with no answer.
func (t *receiveTerm) noteInHand() (done func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.moving, t.moved = true, make(map[noteKey]notedMessage, len(t.unsettled))
	for m := range t.unsettled {
		t.note(m)
	}
	return func() {
		t.mu.Lock()
		t.moving = false
		t.mu.Unlock()
	}
}

func (t *receiveTerm) note(m *nats.Msg) {
	if key := noteKeyOf(m); key.sequence > 0 {
		t.moved[key] = notedMessage{}
	}
}

// settlesCopy reports whether m is a copy of a noted message, which no handler gets. While the noted
// message is in hand, its own answer will settle both. A copy that comes after that answer gets the
// same one, also in a term that ends: NATS may have lost the first, and would send the message again
// after each ack wait. A copy has the sequence and the stored time of its message. The sequence alone
// would not do: a stream that is made anew counts from 1 again, and its new message has to be handled.
func (t *receiveTerm) settlesCopy(m *nats.Msg) bool {
	if len(t.moved) == 0 {
		return false
	}
	noted, copied := t.moved[noteKeyOf(m)]
	if copied && noted.answered {
		var client *bus.Client
		if t.receiver != nil {
			client = t.receiver.client
		}
		_ = sendDurableAnswer(client, m, noted.answer, 0)
	}
	return copied
}

func (t *receiveTerm) noteAnswer(m *nats.Msg, kind durableReplyKind) {
	if len(t.moved) == 0 {
		return
	}
	key := noteKeyOf(m)
	if _, noted := t.moved[key]; noted {
		t.moved[key] = notedMessage{answered: true, answer: kind}
	}
}

func (t *receiveTerm) sentAgain(m *nats.Msg) {
	if len(t.moved) > 0 {
		delete(t.moved, noteKeyOf(m))
	}
}

func noteKeyOf(m *nats.Msg) noteKey {
	meta, err := m.Metadata()
	if err != nil {
		return noteKey{}
	}
	return noteKey{sequence: meta.Sequence.Stream, storedAt: meta.Timestamp.UnixNano()}
}

func (t *receiveTerm) stopHandling() {
	t.closingOnce.Do(func() { close(t.closing) })
}

func (t *receiveTerm) close() {
	t.mu.Lock()
	t.closed = true
	t.mu.Unlock()
	t.stopHandling()
}

func (t *receiveTerm) handBack(delay time.Duration) {
	t.mu.Lock()
	defer t.mu.Unlock()
	batch := t.takeQueuedLocked()
	sortByStreamSequence(batch)
	t.handedBack, t.handBackDelay = map[uint64]int{}, delay
	for _, m := range batch {
		t.handBackLocked(m)
	}
}

func (t *receiveTerm) handBackLocked(m *nats.Msg) {
	t.sentAgain(m)
	if meta, err := m.Metadata(); err == nil {
		naks := t.handedBack[meta.Sequence.Stream]
		if naks >= handBackNaksMax {
			t.dropped++
			return
		}
		t.handedBack[meta.Sequence.Stream] = naks + 1
		if naks > 0 {
			t.renaked++
		} else {
			t.naked++
		}
	} else {
		t.naked++
	}
	_ = t.publishAnswer(m, durableNak, t.handBackDelay)
}

func (t *receiveTerm) handBackCounts() (naked, renaked, dropped int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.naked, t.renaked, t.dropped
}

func (t *receiveTerm) takeQueued() []*nats.Msg {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.takeQueuedLocked()
}

func (t *receiveTerm) takeQueuedLocked() []*nats.Msg {
	if t.holding {
		t.gatherLocked()
	}
	queued := t.held
	t.held = nil
	for {
		select {
		case m := <-t.queue:
			queued = append(queued, m)
		default:
			for _, m := range queued {
				delete(t.unsettled, m)
			}
			return queued
		}
	}
}

func (t *receiveTerm) settled(m *nats.Msg) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, unanswered := t.unsettled[m]; unanswered {
		delete(t.unsettled, m)
		t.sentAgain(m)
	}
}

func (t *receiveTerm) publishAnswer(m *nats.Msg, kind durableReplyKind, delay time.Duration) error {
	if t.receiver == nil {
		return publishDurableAnswer(nil, "", m, kind, delay)
	}
	return publishDurableAnswer(t.receiver.client, t.receiver.consumer, m, kind, delay)
}

func (t *receiveTerm) answer(m *nats.Msg, kind durableReplyKind, delay time.Duration) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, pending := t.unsettled[m]; !pending {
		return nats.ErrMsgAlreadyAckd
	}
	err := t.publishAnswer(m, kind, delay)
	if err != nil || kind == durableProgress {
		return err
	}
	delete(t.unsettled, m)
	if kind == durableNak {
		t.sentAgain(m)
	} else {
		t.noteAnswer(m, kind)
	}
	return nil
}

func (t *receiveTerm) gather(done bool) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	if done {
		t.holding = false
	}
	return t.gatherLocked()
}

func (t *receiveTerm) gatherLocked() int {
	for {
		select {
		case m := <-t.queue:
			t.held = append(t.held, m)
		default:
			sortByStreamSequence(t.held)
			return distinctMessages(t.held)
		}
	}
}

func distinctMessages(messages []*nats.Msg) int {
	sequences := make(map[uint64]struct{}, len(messages))
	unreadable := 0
	for _, m := range messages {
		meta, err := m.Metadata()
		if err != nil {
			unreadable++
			continue
		}
		sequences[meta.Sequence.Stream] = struct{}{}
	}
	return len(sequences) + unreadable
}

func (t *receiveTerm) nextHeld() *nats.Msg {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.held) == 0 {
		return nil
	}
	m := t.held[0]
	t.held = t.held[1:]
	return m
}

func sortByStreamSequence(messages []*nats.Msg) {
	var positions []int
	var readable []*nats.Msg
	sequences := map[*nats.Msg]uint64{}
	for index, m := range messages {
		meta, err := m.Metadata()
		if err != nil {
			continue
		}
		positions = append(positions, index)
		readable = append(readable, m)
		sequences[m] = meta.Sequence.Stream
	}
	slices.SortStableFunc(readable, func(a, b *nats.Msg) int { return cmp.Compare(sequences[a], sequences[b]) })
	for index, position := range positions {
		messages[position] = readable[index]
	}
}

func (t *receiveTerm) handle(r *durableReceiver) {
	defer close(t.handled)
	if t.hold > 0 && !t.settle(r, t.hold) {
		return
	}
	for {
		select {
		case <-t.closing:
			return
		default:
		}
		m := t.nextHeld()
		if m == nil {
			select {
			case <-t.closing:
				return
			case m = <-t.queue:
			}
		}
		if r.holds(t.leaseTerm) {
			r.handle(t.handling, m)
		}
		t.settled(m)
	}
}

func (r *durableReceiver) holds(term uint64) bool {
	if r.lease == nil {
		return true
	}
	status := r.lease.Status()
	return status.Holding && status.Term == term
}

func (t *receiveTerm) settle(r *durableReceiver, hold time.Duration) bool {
	t.mu.Lock()
	t.holding = true
	t.mu.Unlock()
	start := time.Now()
	ctx, cancel := context.WithTimeout(t.handling, hold)
	defer cancel()
	go func() {
		select {
		case <-t.closing:
			cancel()
		case <-ctx.Done():
		}
	}()
	limit := time.NewTimer(hold)
	defer limit.Stop()
	poll := time.NewTicker(r.timing.settlePoll)
	defer poll.Stop()
	outcome, pending, failing := "cap", -1, false
read:
	for {
		held := t.gather(false)
		info, err := listenerDurable(ctx, r.client, r.consumer)
		switch {
		case err == nil && info != nil:
			if failing {
				failing = false
				r.logger.Info("settle hold: durable read recovered", slog.String("consumer", r.consumer))
			}
			pending = info.NumAckPending
			if pending <= held {
				outcome = "settled"
				break read
			}
		case ctx.Err() == nil && !failing:
			failing = true
			reason := "the durable consumer does not exist"
			if err != nil {
				reason = err.Error()
			}
			r.logger.Warn("settle hold: durable read failed; holding on", slog.String("consumer", r.consumer), slog.String("error", reason))
		}
		select {
		case <-t.closing:
			return false
		case <-limit.C:
			break read
		case <-poll.C:
		}
	}
	held := t.gather(true)
	if r.lease != nil {
		r.lease.Settled(t.leaseTerm)
	}
	r.logger.Info("settle hold ended; delivering the held messages in stream order",
		slog.String("consumer", r.consumer),
		slog.String("outcome", outcome),
		slog.Int64("held_ms", time.Since(start).Milliseconds()),
		slog.Int("messages", held),
		slog.Int("ack_pending", pending),
	)
	return true
}

func (t *receiveTerm) keepAlive(interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-t.stopped:
			return
		case <-ticker.C:
		}
		t.mu.Lock()
		unsettled := make([]*nats.Msg, 0, len(t.unsettled))
		for m := range t.unsettled {
			unsettled = append(unsettled, m)
		}
		t.mu.Unlock()
		for _, m := range unsettled {
			_ = t.answer(m, durableProgress, 0)
		}
	}
}
