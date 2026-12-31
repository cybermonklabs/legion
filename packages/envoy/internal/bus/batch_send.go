package bus

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/synadia-io/orbit.go/jetstreamext"

	"github.com/sjawhar/envoy/clock"
)

type batchSend struct {
	w         *window
	ctx       context.Context
	cancel    context.CancelCauseFunc
	life      <-chan struct{}
	messages  []*nats.Msg
	answers   []*answerSlot
	covered   int
	js        *writeReporter
	publisher fastPublisher
	givenUp   bool
	reported  batchReport
	outcome   BatchOutcome
}

type firstAnswer struct {
	ack *jetstreamext.FastPubAck
	err error
}

type batchReport struct {
	mu   sync.Mutex
	err  error
	gate uint64
}

func (w *window) publishBatch(parent context.Context, messages []*nats.Msg, answers []*answerSlot) BatchOutcome {
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	b := &batchSend{w: w, ctx: ctx, cancel: cancel, life: w.lifeEnded(), messages: messages, answers: answers}
	defer w.keepOldServersOut()()
	if followedLife(w.conn) != b.life {
		b.outcome.Err = b.lost()
		return b.outcome
	}
	b.watch()
	if err := b.open(); err != nil {
		b.outcome.Err = err
		return b.outcome
	}
	if err := b.handOff(); b.outcome.Err == nil {
		b.settle(err)
	}
	b.end()
	return b.outcome
}

func (b *batchSend) watch() {
	signal := b.w.client.refusalSignal()
	sentAt := time.Now()
	go func() {
		for {
			select {
			case <-b.ctx.Done():
				return
			case <-b.life:
				b.cancel(ErrUnavailable)
				return
			case <-signal:
				signal = b.w.client.refusalSignal()
				for _, msg := range b.messages {
					if denied := b.w.client.deniedPublish(msg.Subject, sentAt); denied != nil {
						b.cancel(&BatchStopError{Cause: denied})
						return
					}
				}
			}
		}
	}()
}

func (b *batchSend) check() error {
	if b.w.answers.isStopped() {
		return ErrWindowStopped
	}
	if !b.w.current() {
		return b.lost()
	}
	if err := b.w.expired(); err != nil {
		return err
	}
	return context.Cause(b.ctx)
}

func (b *batchSend) lost() error {
	return fmt.Errorf("bus: %w: the window's connection was lost or reconnected during its fast batch", ErrUnavailable)
}

func (b *batchSend) open() error {
	gate, err := b.w.batchGate(b.ctx, publishAcknowledgementTimeout)
	b.outcome.Gate = gate
	if err != nil {
		if own := b.check(); own != nil {
			return own
		}
		return &BatchStopError{Cause: err}
	}
	if err := b.check(); err != nil {
		return err
	}
	jsWait := b.w.client.jetStreamDefaultTimeout
	if jsWait <= 0 {
		jsWait = b.w.client.jetStreamWait()
	}
	js, err := jetstream.New(b.w.conn, jetstream.WithDefaultTimeout(max(jsWait, publishAcknowledgementTimeout)))
	if err != nil {
		return &BatchStopError{Cause: err}
	}
	b.js = &writeReporter{JetStream: js, asked: make(chan struct{})}
	b.publisher, err = b.w.newFastPublisher(b.js,
		jetstreamext.FastPublishFlowControl{AckTimeout: b.w.orbitAckTimeout(), MaxOutstandingAcks: uint16(len(b.messages))},
		jetstreamext.WithFastPublisherErrorHandler(func(err error) { b.reported.take(err, b.w.client) }))
	if err != nil {
		return &BatchStopError{Cause: err}
	}
	b.js.made.Store(true)
	return b.w.fenced()
}

func (r *batchReport) take(err error, c *Client) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return
	}
	r.err = err
	if errors.Is(err, jetstreamext.ErrFastBatchNotEnabled) {
		r.gate = c.batchGateReads.Add(1)
	}
}

func (r *batchReport) read() (error, uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.err, r.gate
}

func (b *batchSend) handOff() error {
	last := len(b.messages) - 1
	for i, msg := range b.messages {
		if err := b.check(); err != nil {
			b.outcome.Err = err
			return nil
		}
		if b.publisher.IsClosed() {
			return jetstreamext.ErrBatchClosed
		}
		b.outcome.Sent++
		var err error
		switch i {
		case 0:
			err = b.first(msg)
		case last:
			err = b.commit(msg)
		default:
			err = b.add(msg)
		}
		if b.givenUp {
			return err
		}
		if err != nil {
			if (i == 0 && !b.publisher.IsClosed()) || orbitUnsent(err) {
				b.outcome.Sent--
			}
			return err
		}
	}
	return nil
}

func (b *batchSend) first(msg *nats.Msg) error {
	began := time.Now()
	ack, err := b.firstAnswer(msg)
	if ack != nil {
		b.store(int(ack.AckSequence))
		b.w.client.observeAcknowledgedSend(time.Since(began))
	}
	return err
}

func (b *batchSend) firstAnswer(msg *nats.Msg) (*jetstreamext.FastPubAck, error) {
	answered := make(chan firstAnswer, 1)
	go func() {
		ack, err := b.publisher.AddMsg(msg)
		answered <- firstAnswer{ack, err}
	}()
	ctx, cancel := b.w.batchAckContext(b.ctx)
	defer cancel()
	var due <-chan time.Time
	var timer clock.Timer
	if b.w.deadline != nil {
		timer = b.w.client.windowTime().NewTimerAt(b.w.deadline())
		defer timer.Stop()
		due = timer.C()
	}
	for {
		select {
		case got := <-answered:
			return got.ack, got.err
		case <-ctx.Done():
		case <-due:
		}
		select {
		case got := <-answered:
			return got.ack, got.err
		default:
		}
		ended := b.check()
		if ended == nil && ctx.Err() == nil {
			timer.ResetAt(b.w.deadline())
			continue
		}
		return b.giveUp(answered, ended)
	}
}

func (b *batchSend) giveUp(answered <-chan firstAnswer, ended error) (*jetstreamext.FastPubAck, error) {
	select {
	case got := <-answered:
		return got.ack, got.err
	case <-b.js.asked:
	}
	if b.publisher.IsClosed() {
		got := <-answered
		return got.ack, got.err
	}
	b.givenUp = true
	go func() {
		<-answered
		b.w.finishClose(b.publisher, b.life, publishAcknowledgementTimeout)
	}()
	b.outcome.Err = ended
	if ended == nil {
		return nil, fmt.Errorf("the batch's first message: %w", context.DeadlineExceeded)
	}
	return nil, nil
}

func (b *batchSend) add(msg *nats.Msg) error {
	ack, err := b.publisher.AddMsg(msg)
	if ack != nil {
		b.store(int(ack.AckSequence))
	}
	return err
}

func (b *batchSend) commit(msg *nats.Msg) error {
	began := time.Now()
	ctx, cancel := b.w.batchAckContext(b.ctx)
	ack, err := b.publisher.CommitMsg(ctx, msg)
	whole := uint64(len(b.messages))
	if err == nil && ack != nil && ack.BatchSize == whole {
		b.outcome.Gate = b.w.client.batchGateReads.Add(1)
	}
	cancel()
	if ack == nil {
		return err
	}
	b.store(min(len(b.messages), int(ack.BatchSize)))
	b.w.client.observeAcknowledgedSend(time.Since(began))
	if ack.BatchSize != whole {
		return fmt.Errorf("commit covered %d of %d messages", ack.BatchSize, len(b.messages))
	}
	return err
}

func (b *batchSend) store(stored int) {
	b.outcome.Stored = max(b.outcome.Stored, stored)
	if covered := min(b.outcome.Stored, len(b.answers)); covered > b.covered {
		b.w.answers.cover(b.answers[b.covered:covered])
		b.covered = covered
	}
}

func (b *batchSend) settle(err error) {
	if err == nil && b.outcome.Stored == len(b.messages) {
		return
	}
	if !b.w.current() {
		b.outcome.Err = b.lost()
		return
	}
	if ended := context.Cause(b.ctx); ended != nil {
		b.outcome.Err = ended
		return
	}
	cause, refusedAt := b.reported.read()
	notEnabled := !errors.Is(err, nats.ErrMaxPayload) &&
		(errors.Is(err, jetstreamext.ErrFastBatchNotEnabled) || errors.Is(cause, jetstreamext.ErrFastBatchNotEnabled))
	if notEnabled {
		b.outcome.Gate = refusedAt
		if b.outcome.Gate == 0 {
			b.outcome.Gate = b.w.client.batchGateReads.Add(1)
		}
	}
	if cause != nil {
		b.w.client.log().Warn("bus: the stream reported a fast batch error", "sent", b.outcome.Sent, "stored", b.outcome.Stored, "error", cause)
	}
	if errors.Is(err, nats.ErrMaxPayload) {
		cause = b.w.publishRefusal(err, b.messages[min(b.outcome.Sent, len(b.messages)-1)])
	} else if refusal := b.w.publishRefusal(err, b.messages[0]); errors.Is(refusal, ErrUnavailable) {
		b.outcome.Err = refusal
		return
	}
	if notEnabled {
		cause = ErrStreamTakesNoBatch
	}
	if cause == nil {
		cause = err
	}
	if errors.Is(err, jetstreamext.ErrFastBatchUnknownID) || errors.Is(err, nats.ErrNoResponders) || errors.Is(err, context.DeadlineExceeded) || orbitAnswerTimedOut(err) {
		b.outcome.Err = fmt.Errorf("bus: %w: %v", ErrNotAcknowledged, err)
	} else {
		b.outcome.Err = &BatchStopError{Cause: cause}
	}
}

func (b *batchSend) end() {
	if b.givenUp || b.outcome.Err == nil || b.outcome.Sent == 0 || b.publisher.IsClosed() {
		return
	}
	if b.w.answers.isStopped() {
		go b.w.finishClose(b.publisher, b.life, publishAcknowledgementTimeout)
		return
	}
	if ack := b.w.closeBatch(b.w.answers.halting(), b.publisher, b.life, publishAcknowledgementTimeout); ack != nil {
		b.store(min(len(b.messages), int(ack.BatchSize)))
	}
	if !b.publisher.IsClosed() {
		go b.w.finishClose(b.publisher, b.life, publishAcknowledgementTimeout)
	}
}

func (w *window) keepOldServersOut() (release func()) {
	dialer, ours := w.conn.Opts.CustomDialer.(*severableDialer)
	if !ours {
		return func() {}
	}
	return dialer.holdForBatch()
}

// closeBatch closes the batch only within life, its wait for the answer included: orbit.go v0.4.0
// pings as it waits, and the close and each ping are empty messages on the batch's first subject,
// which a server before 2.14, reached by a reconnect, would store as messages of their own.
func (w *window) closeBatch(parent context.Context, publisher fastPublisher, life <-chan struct{}, wait time.Duration) *jetstreamext.BatchAck {
	defer w.keepOldServersOut()()
	if followedLife(w.conn) != life {
		return nil
	}
	ctx, cancel := context.WithTimeout(parent, wait)
	defer cancel()
	go func() {
		select {
		case <-life:
			cancel()
		case <-ctx.Done():
		}
	}()
	ack, _ := publisher.Close(ctx)
	return ack
}

// finishClose ends an open batch, trying again every reconnectRecheck and at each
// change of the connection's life, so its acknowledgement subscription never outlasts it: with
// closeBatch while original, the batch's own life, goes on, since nats.go can refuse one write on a
// connection that lives, and with endBatchLocally on any later one.
func (w *window) finishClose(publisher fastPublisher, original <-chan struct{}, wait time.Duration) {
	for !publisher.IsClosed() {
		_ = waitWhileConnecting(context.Background(), w.conn)
		life := CurrentLife(w.conn)
		if w.conn.IsClosed() {
			return
		}
		if life == original {
			w.closeBatch(context.Background(), publisher, original, wait)
		} else {
			endBatchLocally(publisher)
		}
		if publisher.IsClosed() {
			return
		}
		recheck := w.client.ownClock().NewTimer(reconnectRecheck)
		select {
		case <-life:
		case <-recheck.C():
		}
		recheck.Stop()
	}
}

// batchAckContext bounds a commit's wait on the client's acknowledgement clock where a test set one,
// and on the wall clock otherwise. publishBatch sets the publisher's AckTimeout past it, so a lost
// commit answer ends on this deadline rather than on orbit.go's unexported timeout.
func (w *window) batchAckContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if w.client.customAcknowledgementClock() {
		return w.client.publishAcknowledgementClock.WithTimeout(ctx, publishAcknowledgementTimeout)
	}
	return context.WithTimeout(ctx, publishAcknowledgementTimeout)
}
