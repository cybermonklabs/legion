package bus

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
)

const publishAcknowledgementTimeout = 5 * time.Second

var ErrUnavailable = errors.New("NATS is unreachable")

var ErrNotAcknowledged = errors.New("NATS did not acknowledge the publish")

var ErrNotCaptured = errors.New("the stream does not capture the topic")

var ErrWindowDeadline = errors.New("the window's deadline has passed")

type Sender interface {
	PublishAsync(item contracts.Envelope) <-chan error
	PublishStoredAsync(subject string, item contracts.Envelope, msgID string) <-chan error
	Request(subject string, item contracts.Envelope, opts RequestOptions) <-chan error
	Probe(timeout time.Duration) error
}

type RequestOptions struct {
	MsgID   string
	Timeout time.Duration
}

func (c *Client) WindowUntil(deadline func() time.Time) Sender {
	return &window{client: c, deadline: deadline}
}

type window struct {
	client   *Client
	deadline func() time.Time

	pinning               sync.Mutex
	conn                  *nats.Conn
	js                    nats.JetStreamContext
	life                  <-chan struct{}
	afterConnected        atomic.Pointer[func()]
	pinCountRead          atomic.Pointer[func()]
	connectionWaitEntered atomic.Pointer[func()]
	requestSubscribed     atomic.Pointer[func()]
	requestDeadlineSet    atomic.Pointer[func(deadline time.Time)]
	requestWaitBegins     atomic.Pointer[func(replies <-chan *nats.Msg)]
}

func (w *window) PublishAsync(item contracts.Envelope) <-chan error {
	return outcomeOf(w.send(item.Topic, item, StoredMsgID(item)))
}

func (w *window) PublishStoredAsync(subject string, item contracts.Envelope, msgID string) <-chan error {
	return outcomeOf(w.send(subject, item, msgID))
}

func outcomeOf(answer func() error, err error) <-chan error {
	outcome := make(chan error, 1)
	if err != nil {
		outcome <- err
		return outcome
	}
	go func() { outcome <- answer() }()
	return outcome
}

func (w *window) send(subject string, item contracts.Envelope, msgID string) (func() error, error) {
	if err := w.expired(); err != nil {
		return nil, err
	}
	if err := checkSubject(subject); err != nil {
		return nil, err
	}
	if !StreamCaptures(subject) {
		return nil, fmt.Errorf("bus: %w: %q", ErrNotCaptured, subject)
	}
	data, err := json.Marshal(item)
	if err != nil {
		return nil, err
	}
	msg := &nats.Msg{Subject: subject, Data: data, Header: windowHeader(msgID)}
	if err := w.client.checkSend(msg); err != nil {
		return nil, err
	}
	if err := w.pinToSend(); err != nil {
		return nil, err
	}
	return w.sendJetStream(msg)
}

func (w *window) pin(wait time.Duration) error {
	w.pinning.Lock()
	pinned := w.life != nil
	w.pinning.Unlock()
	if !pinned {
		if err := w.pinFirst(wait); err != nil {
			return err
		}
	}
	if !w.current() {
		return fmt.Errorf("bus: %w: the window's connection was lost or reconnected since its first send", ErrUnavailable)
	}
	return nil
}

func (w *window) pinFirst(wait time.Duration) error {
	ctx, cancel := w.client.windowTime().WithTimeout(context.Background(), wait)
	defer cancel()
	type connection struct {
		conn *nats.Conn
		js   nats.JetStreamContext
		life <-chan struct{}
	}
	if entered := w.connectionWaitEntered.Load(); entered != nil {
		(*entered)()
	}
	got, _, err := Bounded(ctx, nil, func() (connection, error) {
		for {
			if err := w.client.ensureConnWithContext(ctx); err != nil {
				return connection{}, err
			}
			w.client.mu.Lock()
			pinned := connection{conn: w.client.Conn, js: w.client.js}
			w.client.mu.Unlock()
			life := lifeOf(pinned.conn)
			ch := life.current()
			if !pinned.conn.IsConnected() {
				continue
			}
			if connected := w.afterConnected.Load(); connected != nil {
				(*connected)()
			}
			count := pinned.conn.Stats().Reconnects
			if read := w.pinCountRead.Load(); read != nil {
				(*read)()
			}
			life.settle()
			if !life.pinIf(ch, count) {
				continue
			}
			pinned.life = ch
			return pinned, nil
		}
	})
	if err != nil {
		return fmt.Errorf("bus: %w: %w", ErrUnavailable, err)
	}
	w.pinning.Lock()
	defer w.pinning.Unlock()
	if w.life == nil {
		w.conn, w.js, w.life = got.conn, got.js, got.life
	}
	return nil
}

func (w *window) expired() error {
	if w.deadline != nil && !w.client.windowTime().Now().Before(w.deadline()) {
		return fmt.Errorf("bus: %w", ErrWindowDeadline)
	}
	return nil
}

func (w *window) pinToSend() error {
	if w.deadline == nil {
		return w.pin(publishAcknowledgementTimeout)
	}
	remaining := w.deadline().Sub(w.client.windowTime().Now())
	if remaining <= 0 {
		return fmt.Errorf("bus: %w", ErrWindowDeadline)
	}
	pinned := w.pin(min(publishAcknowledgementTimeout, remaining))
	if err := w.expired(); err != nil {
		return err
	}
	return pinned
}

func (c *Client) windowTime() clock.Clock {
	return cmp.Or(c.windowClock, clock.Real())
}

const ConnLockWait = 100 * time.Millisecond

func (w *window) current() bool {
	return lifeCurrent(w.lifeEnded())
}

func (w *window) lifeEnded() <-chan struct{} {
	w.pinning.Lock()
	defer w.pinning.Unlock()
	return w.life
}

func windowHeader(msgID string) nats.Header {
	header := nats.Header{nats.ExpectedStreamHdr: []string{Stream}}
	if msgID != "" {
		header[nats.MsgIdHdr] = []string{msgID}
	}
	return header
}

func (w *window) sendJetStream(msg *nats.Msg) (func() error, error) {
	signal := w.client.refusalSignal()
	sentAt := time.Now()
	future, err := w.js.PublishMsgAsync(msg)
	if err != nil {
		return nil, w.unsent(err, msg)
	}
	return func() error { return w.acknowledged(future, msg.Subject, sentAt, signal) }, nil
}

const requestReplies = 4

func (w *window) Request(subject string, item contracts.Envelope, opts RequestOptions) <-chan error {
	return outcomeOf(w.request(subject, item, opts))
}

func (w *window) request(subject string, item contracts.Envelope, opts RequestOptions) (func() error, error) {
	if err := w.expired(); err != nil {
		return nil, err
	}
	if opts.MsgID == "" {
		return nil, fmt.Errorf("%w: to %q", ErrNoForwardMsgID, subject)
	}
	if err := checkSubject(subject); err != nil {
		return nil, err
	}
	data, err := json.Marshal(item)
	if err != nil {
		return nil, err
	}
	msg := &nats.Msg{Subject: subject, Data: data, Header: windowHeader(opts.MsgID)}
	if err := w.client.checkSend(msg); err != nil {
		return nil, err
	}
	if err := w.pinToSend(); err != nil {
		return nil, err
	}
	ended := w.lifeEnded()
	msg.Reply = w.conn.NewInbox()
	replies := make(chan *nats.Msg, requestReplies)
	inboxSub, err := w.conn.ChanSubscribe(msg.Reply, replies)
	if err != nil {
		return nil, w.unsent(err, msg)
	}
	if subscribed := w.requestSubscribed.Load(); subscribed != nil {
		(*subscribed)()
	}
	timeout := cmp.Or(opts.Timeout, publishAcknowledgementTimeout)
	deadline := time.Now().Add(timeout)
	if set := w.requestDeadlineSet.Load(); set != nil {
		(*set)(deadline)
	}
	before, err := w.observeToSend(deadline)
	if err != nil {
		endReplies(inboxSub, false)
		return nil, err
	}
	signal := w.client.refusalSignal()
	sentAt := time.Now()
	if err := w.conn.PublishMsg(msg); err != nil {
		endReplies(inboxSub, false)
		return nil, w.unsent(err, msg)
	}
	return func() error {
		replied := false
		defer func() { endReplies(inboxSub, replied && w.current()) }()
		var ackWait context.Context
		if w.client.customAcknowledgementClock() {
			var cancel context.CancelFunc
			ackWait, cancel = w.client.publishAcknowledgementClock.WithTimeout(context.Background(), timeout)
			defer cancel()
		}
		flushed := make(chan error, 1)
		go func() {
			if tick := w.client.beforeRequestFlush; tick != nil {
				tick()
			}
			ctx := context.Background()
			if w.client.windowClock != nil {
				var cancel context.CancelFunc
				ctx, cancel = context.WithDeadline(ctx, deadline)
				defer cancel()
			}
			flushed <- w.client.confirmFlushed(ctx, w.conn, subject, before, deadline)
		}()
		denied := func() error { return w.client.deniedPublish(subject, sentAt) }
		var unconfirmed error
		settleFlush := func(err error) error {
			flushed = nil
			if err == nil {
				return nil
			}
			if errors.Is(err, ErrPublishDenied) {
				return err
			}
			if denial := denied(); denial != nil {
				return denial
			}
			unconfirmed = err
			if !errors.Is(err, ErrPublishUnconfirmed) {
				unconfirmed = fmt.Errorf("%w: %w", ErrPublishUnconfirmed, err)
			}
			return nil
		}
		drained := func() (bool, error) {
			for len(replies) > 0 {
				if settled, err := requestOutcome(subject, <-replies); settled {
					return true, err
				}
			}
			return false, nil
		}
		lost := func() error {
			return fmt.Errorf("bus: %w: the window's connection was lost or reconnected before the request to %q was answered", ErrUnavailable, subject)
		}
		if begins := w.requestWaitBegins.Load(); begins != nil {
			(*begins)(replies)
		}
		var expired <-chan time.Time
		var flushSettled func()
		if expiry := w.client.requestExpiry; expiry != nil {
			expired, flushSettled = expiry(deadline)
		}
		var acknowledgementDue <-chan struct{}
		if ackWait != nil {
			acknowledgementDue = ackWait.Done()
		} else if expired == nil {
			timer := time.NewTimer(time.Until(deadline))
			defer timer.Stop()
			expired = timer.C
		}
		timedOut := func() error {
			if settled, err := drained(); settled {
				return err
			}
			if !w.current() {
				return lost()
			}
			if flushed != nil {
				if settled := settleFlush(<-flushed); settled != nil {
					return settled
				}
			}
			if denial := denied(); denial != nil {
				return denial
			}
			if unconfirmed != nil {
				return fmt.Errorf("bus: request to %q: %w: %w", subject, ErrNotAcknowledged, unconfirmed)
			}
			return fmt.Errorf("bus: request to %q: %w", subject, ErrNotAcknowledged)
		}
		for {
			if sleeping := w.client.beforeRequestWait; sleeping != nil {
				sleeping(ended)
			}
			select {
			case <-signal:
				signal = w.client.refusalSignal()
				if denial := denied(); denial != nil {
					return denial
				}
			case err := <-flushed:
				if settled := settleFlush(err); settled != nil {
					return settled
				}
				if flushSettled != nil {
					flushSettled()
				}
			case reply := <-replies:
				if settled, err := requestOutcome(subject, reply); settled {
					replied = true
					return err
				}
			case <-ended:
				if settled, err := drained(); settled {
					return err
				}
				return lost()
			case <-expired:
				return timedOut()
			case <-acknowledgementDue:
				return timedOut()
			}
		}
	}, nil
}

func (w *window) observeToSend(deadline time.Time) (connState, error) {
	var windowEnds time.Time
	if w.deadline != nil {
		windowEnds = w.deadline()
		if w.client.windowClock == nil && windowEnds.Before(deadline) {
			deadline = windowEnds
		}
	}
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	if w.deadline != nil && w.client.windowClock != nil {
		windowTime := w.client.windowTime()
		var cancelWindow context.CancelFunc
		ctx, cancelWindow = windowTime.WithTimeout(ctx, windowEnds.Sub(windowTime.Now()))
		defer cancelWindow()
	}
	before, answered := observeWithin(ctx, w.conn)
	if err := w.expired(); err != nil {
		return connState{}, err
	}
	if !answered {
		return connState{}, reconnectingSend{refusal: fmt.Errorf("bus: %w: %w", ErrUnavailable, ctx.Err())}
	}
	return before, nil
}

type replyAck struct {
	nats.PubAck
	Error *nats.APIError `json:"error"`
}

func acknowledgement(reply *nats.Msg) (replyAck, bool) {
	var ack replyAck
	if json.Unmarshal(reply.Data, &ack) != nil || ack.Stream == "" {
		return replyAck{}, false
	}
	return ack, true
}

func requestOutcome(subject string, reply *nats.Msg) (bool, error) {
	ack, ok := acknowledgement(reply)
	if !ok || (ack.Error == nil && ack.Sequence == 0) {
		return false, nil
	}
	if ack.Error != nil {
		if errors.Is(ack.Error, expectedStreamMismatch) {
			return true, fmt.Errorf("bus: request to %q: expected stream %q: %w", subject, Stream, ack.Error)
		}
		return true, fmt.Errorf("bus: request to %q: the stream refused the copy: %w", subject, streamFull(ack.Error))
	}
	if ack.Stream != Stream {
		return true, fmt.Errorf("bus: request to %q: expected stream %q, acknowledged by %q", subject, Stream, ack.Stream)
	}
	return true, nil
}

func (w *window) Probe(timeout time.Duration) error {
	if err := w.pin(timeout); err != nil {
		return err
	}
	if err := w.probeFlush(timeout); err != nil {
		return fmt.Errorf("bus: %w: the flush probe failed: %w", ErrUnavailable, err)
	}
	if !w.current() {
		return fmt.Errorf("bus: %w: the window's connection was lost or reconnected since its first send", ErrUnavailable)
	}
	return nil
}

func (w *window) probeFlush(timeout time.Duration) error {
	return w.client.flushWithin(context.Background(), w.conn, timeout)
}

var expectedStreamMismatch = &nats.APIError{ErrorCode: 10060}

func (w *window) acknowledged(future nats.PubAckFuture, topic string, sentAt time.Time, signal <-chan struct{}) error {
	var expired <-chan struct{}
	if w.client.customAcknowledgementClock() {
		ctx, cancel := w.client.publishAcknowledgementClock.WithTimeout(context.Background(), publishAcknowledgementTimeout)
		defer cancel()
		expired = ctx.Done()
	}
	ok, failed := future.Ok(), future.Err()
	failure := func(err error) error {
		if denied := w.client.deniedPublish(topic, sentAt); denied != nil {
			return denied
		}
		if !w.current() || errors.Is(err, nats.ErrDisconnected) {
			return fmt.Errorf("bus: %w: %w", ErrUnavailable, err)
		}
		if errors.Is(err, expectedStreamMismatch) {
			return fmt.Errorf("bus: %w: expected stream %q: %w", ErrNotAcknowledged, Stream, err)
		}
		if errors.Is(err, nats.ErrAsyncPublishTimeout) || errors.Is(err, nats.ErrNoResponders) {
			return fmt.Errorf("bus: %w: %w", ErrNotAcknowledged, err)
		}
		return streamFull(err)
	}
	for {
		select {
		case <-ok:
			return nil
		case err := <-failed:
			return failure(err)
		case <-expired:
			select {
			case <-ok:
				return nil
			case err := <-failed:
				return failure(err)
			default:
				return failure(nats.ErrAsyncPublishTimeout)
			}
		case <-signal:
			signal = w.client.refusalSignal()
			if denied := w.client.deniedPublish(topic, sentAt); denied != nil {
				return denied
			}
		}
	}
}

func (w *window) unsent(err error, msg *nats.Msg) error {
	if !w.current() || errors.Is(err, nats.ErrConnectionClosed) || errors.Is(err, nats.ErrConnectionDraining) ||
		errors.Is(err, nats.ErrConnectionReconnecting) || errors.Is(err, nats.ErrReconnectBufExceeded) ||
		errors.Is(err, nats.ErrTooManyStalledMsgs) {
		return Reconnecting(fmt.Errorf("bus: %w: %w", ErrUnavailable, err))
	}
	return w.client.refused(err, msg)
}
