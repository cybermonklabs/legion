package bus

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
)

const asyncPublisherCapacity = 4000

type asyncPublisher struct {
	js       nats.JetStreamContext
	life     context.Context
	cancel   context.CancelFunc
	slots    chan struct{}
	finished chan struct{}
	once     sync.Once
	mu       sync.Mutex
	retired  bool
	entering sync.WaitGroup
	pending  sync.WaitGroup
}

func (c *Client) newAsyncPublisher(conn *nats.Conn) (*asyncPublisher, error) {
	if c.effectivePublishAcknowledgementWait().end.IsZero() {
		return nil, nil
	}
	js, err := conn.JetStream(nats.PublishAsyncMaxPending(asyncPublisherCapacity))
	if err != nil {
		return nil, err
	}
	life, cancel := context.WithCancel(context.Background())
	return &asyncPublisher{
		js: js, life: life, cancel: cancel,
		slots: make(chan struct{}, asyncPublisherCapacity), finished: make(chan struct{}),
	}, nil
}

func (c *Client) retainedWaitLifetime() context.Context {
	c.waitLifeOnce.Do(func() { c.waitLife, _ = c.untilStopped() })
	return c.waitLife
}

func (p *asyncPublisher) retire() <-chan struct{} {
	p.once.Do(func() {
		p.mu.Lock()
		p.retired = true
		p.cancel()
		p.mu.Unlock()
		go func() {
			p.js.CleanupPublisher()
			p.entering.Wait()
			p.js.CleanupPublisher()
			p.pending.Wait()
			close(p.finished)
		}()
	})
	return p.finished
}

func (p *asyncPublisher) acquire(ctx context.Context, admission *window) error {
	for {
		if err := admission.expired(); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		select {
		case p.slots <- struct{}{}:
			return nil
		default:
		}
		var timer clock.Timer
		var expired <-chan time.Time
		if admission.deadline != nil {
			timer = admission.client.windowTime().NewTimerAt(admission.deadline())
			expired = timer.C()
		}
		select {
		case p.slots <- struct{}{}:
			if timer != nil {
				timer.Stop()
			}
			return nil
		case <-ctx.Done():
			if timer != nil {
				timer.Stop()
			}
			return ctx.Err()
		case <-p.life.Done():
			if timer != nil {
				timer.Stop()
			}
			return nats.ErrJetStreamPublisherClosed
		case <-expired:
			timer.Stop()
		}
	}
}

func (p *asyncPublisher) publish(ctx context.Context, msg *nats.Msg, admission *window) (nats.PubAckFuture, error) {
	if err := p.acquire(ctx, admission); err != nil {
		return nil, err
	}
	p.mu.Lock()
	if p.retired || ctx.Err() != nil {
		p.mu.Unlock()
		<-p.slots
		if err := admission.expired(); err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return nil, nats.ErrJetStreamPublisherClosed
	}
	p.entering.Add(1)
	p.mu.Unlock()
	defer p.entering.Done()
	if err := admission.expired(); err != nil {
		<-p.slots
		return nil, err
	}
	future, err := p.js.PublishMsgAsync(msg)
	if err != nil {
		<-p.slots
		return nil, err
	}
	cached := &privatePubAck{msg: msg, ok: future.Ok(), failed: future.Err()}
	p.pending.Add(1)
	return cached, nil
}

func (p *asyncPublisher) release(future nats.PubAckFuture, settled bool) {
	defer p.pending.Done()
	defer func() { <-p.slots }()
	if !settled {
		select {
		case <-future.Ok():
		case <-future.Err():
		case <-p.life.Done():
		}
	}
}

type privatePubAck struct {
	msg    *nats.Msg
	ok     <-chan *nats.PubAck
	failed <-chan error
}

func (f *privatePubAck) Ok() <-chan *nats.PubAck { return f.ok }
func (f *privatePubAck) Err() <-chan error       { return f.failed }
func (f *privatePubAck) Msg() *nats.Msg          { return f.msg }

func (w *window) sendUntil(msg *nats.Msg) (func() error, error) {
	publisher := w.publisher
	ctx, cancel := w.client.effectivePublishAcknowledgementWait().end.WithWallDeadline(publisher.life, publishAcknowledgementTimeout)
	if w.client.customAcknowledgementClock() {
		product, release := w.client.publishAcknowledgementClock.WithTimeout(ctx, publishAcknowledgementTimeout)
		wallCancel := cancel
		ctx = product
		cancel = func() { release(); wallCancel() }
	}
	sentAt, signal := time.Now(), w.client.refusalSignal()
	entryReturned := make(chan struct{})
	defer close(entryReturned)
	answer, answered, err := Bounded(ctx, nil, func() (func() error, error) {
		future, err := publisher.publish(ctx, msg, w)
		if err != nil {
			return nil, err
		}
		result := make(chan error, 1)
		go func() {
			err, settled := w.awaitAcknowledgement(ctx, future, msg.Subject, sentAt, signal, w.lifeEnded())
			result <- err
			<-entryReturned
			cancel()
			publisher.release(future, settled)
		}()
		return func() error { return <-result }, nil
	})
	if err != nil {
		expired := ctx.Err() != nil
		cancel()
		if errors.Is(err, ErrWindowDeadline) {
			return nil, w.unsent(err, msg)
		}
		if !answered || expired || errors.Is(err, nats.ErrJetStreamPublisherClosed) {
			return nil, w.publishFailure(nats.ErrAsyncPublishTimeout, msg.Subject, sentAt)
		}
		return nil, w.unsent(err, msg)
	}
	return answer, nil
}

func (w *window) awaitAcknowledgement(ctx context.Context, future nats.PubAckFuture, topic string, sentAt time.Time, signal <-chan struct{}, life <-chan struct{}) (error, bool) {
	ok, failed := future.Ok(), future.Err()
	failure := func(err error) error {
		if life != nil && errors.Is(err, nats.ErrJetStreamPublisherClosed) {
			err = nats.ErrAsyncPublishTimeout
		}
		return w.publishFailure(err, topic, sentAt)
	}
	ready := func() (error, bool) {
		select {
		case <-ok:
			return nil, true
		case err := <-failed:
			return failure(err), true
		default:
			return nil, false
		}
	}
	for {
		if err, done := ready(); done {
			return err, true
		}
		select {
		case <-ok:
			return nil, true
		case err := <-failed:
			return failure(err), true
		case <-ctx.Done():
			if err, done := ready(); done {
				return err, true
			}
			return failure(nats.ErrAsyncPublishTimeout), false
		case <-life:
			if err, done := ready(); done {
				return err, true
			}
			return failure(nats.ErrDisconnected), false
		case <-signal:
			signal = w.client.refusalSignal()
			if denied := w.client.deniedPublish(topic, sentAt); denied != nil {
				return denied, false
			}
		}
	}
}
