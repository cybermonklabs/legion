package main

import (
	"cmp"
	"context"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cybermonklabs/legion/internal/logging"
	"github.com/nats-io/nats.go"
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
	leave            chan struct{}
	leaveOnce        sync.Once

	queue          chan *nats.Msg
	handling       context.Context
	cancel         context.CancelCauseFunc
	closing        chan struct{}
	closingOnce    sync.Once
	handled        chan struct{}
	stopped        chan struct{}
	logger         *logging.Logger
	hold           time.Duration
	leaseTerm      atomic.Uint64
	markReadFailed bool
	settleAsked    chan struct{}

	mu            sync.Mutex
	closed        bool
	holding       bool
	held          []*nats.Msg
	unsettled     map[*nats.Msg]struct{}
	handedBack    map[uint64]int
	handBackDelay time.Duration
	naked         int
	renaked       int
	dropped       int
}

func (t *receiveTerm) intake(m *nats.Msg) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return
	}
	if t.handedBack != nil {
		t.handBackLocked(m)
		return
	}
	select {
	case t.queue <- m:
		t.unsettled[m] = struct{}{}
	default:
		t.logger.Warn("durable message dropped: the local queue is full", slog.Int("capacity", cap(t.queue)))
	}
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
	delete(t.unsettled, m)
	t.mu.Unlock()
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
	if err == nil && kind != durableProgress {
		delete(t.unsettled, m)
	}
	return err
}

func (t *receiveTerm) gather(done bool, also ...uint64) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	if done {
		t.holding = false
	}
	return t.gatherLocked(also...)
}

func (t *receiveTerm) gatherLocked(also ...uint64) int {
	for {
		select {
		case m := <-t.queue:
			t.held = append(t.held, m)
		default:
			sortByStreamSequence(t.held)
			return distinctMessages(t.held, also...)
		}
	}
}

func distinctMessages(messages []*nats.Msg, also ...uint64) int {
	sequences := make(map[uint64]struct{}, len(messages)+len(also))
	unreadable := 0
	for _, m := range messages {
		meta, err := m.Metadata()
		if err != nil {
			unreadable++
			continue
		}
		sequences[meta.Sequence.Stream] = struct{}{}
	}
	for _, seq := range also {
		sequences[seq] = struct{}{}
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
	asked := t.settleAsked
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
			case <-asked:
			case m = <-t.queue:
			}
		}
		select {
		case <-asked:
			asked = nil
			t.holdBack(m)
			if !t.settle(r, r.timing.settleCap) {
				return
			}
			continue
		default:
		}
		if r.holds(t) {
			r.handle(t.handling, m)
		}
		t.settled(m)
	}
}

func (r *durableReceiver) holds(t *receiveTerm) bool {
	l := r.lease.Load()
	if l == nil {
		return true
	}
	status := l.Status()
	return status.Holding && status.Term == t.leaseTerm.Load()
}

func (t *receiveTerm) askSettle() {
	close(t.settleAsked)
}

func (t *receiveTerm) holdBack(m *nats.Msg) {
	if m == nil {
		return
	}
	t.mu.Lock()
	t.held = slices.Insert(t.held, 0, m)
	t.mu.Unlock()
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
	outcome, pending, failing, marked, copies := "cap", -1, false, false, 0
read:
	for {
		holds := r.copiesHeld()
		copies = len(holds)
		inHand := t.gather(false, holds...)
		marked = marked || t.readHandBackMark(ctx, r)
		if marked && time.Since(start) >= r.timing.handBackSettleCap {
			outcome = "handed back"
			break read
		}
		info, err := listenerDurable(ctx, r.client, r.consumer)
		switch {
		case err == nil && info != nil:
			if failing {
				failing = false
				r.logger.Info("settle hold: durable read recovered", slog.String("consumer", r.consumer))
			}
			pending = info.NumAckPending
			if pending <= inHand {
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
	if l := r.lease.Load(); l != nil {
		l.Settled(t.leaseTerm.Load())
	}
	r.logger.Info("settle hold ended; delivering the held messages in stream order",
		slog.String("consumer", r.consumer),
		slog.String("outcome", outcome),
		slog.Int64("held_ms", time.Since(start).Milliseconds()),
		slog.Int("messages", held),
		slog.Int("ack_pending", pending),
		slog.Bool("hand_back_marked", marked),
		slog.Int("copies_held", copies),
	)
	return true
}

func (t *receiveTerm) readHandBackMark(ctx context.Context, r *durableReceiver) bool {
	l := r.lease.Load()
	if l == nil {
		return false
	}
	seen, err := l.HandBackMarked(ctx, t.leaseTerm.Load())
	if err != nil {
		if ctx.Err() == nil && !t.markReadFailed {
			t.markReadFailed = true
			r.logger.Warn("settle hold: hand-back mark read failed; holding on",
				slog.String("consumer", r.consumer), slog.String("error", err.Error()))
		}
		return false
	}
	if !seen {
		return false
	}
	l.SetStaleBinding(t.leaseTerm.Load(), false)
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
