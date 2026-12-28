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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
)

const publishAcknowledgementTimeout = 5 * time.Second

// ErrUnavailable is wrapped by the outcome of a window's send that NATS did not take because of
// the connection rather than the envelope: the client had no connection within the publish window,
// the window's connection had been lost or had reconnected since its first send (so the window
// sent nothing), or the connection was lost or reconnected after the envelope was sent and before
// NATS answered it, so whether it landed is unknown. NATS giving no answer on a connection that
// stayed current is ErrNotAcknowledged instead. Sending it again is safe: a JetStream publish and
// a Request under a MsgId are stored once by the stream, and the receiver of a Request drops a
// repeat by its dedupe key.
var ErrUnavailable = errors.New("NATS is unreachable")

// ErrNotAcknowledged is wrapped by the outcome of a window's send that did not get a JetStream
// acknowledgement on a current connection: the acknowledgement timed out, no responders
// answered, or the server refused the expected stream on an async publish. A refusal of the
// expected stream stores nothing. On a timeout or a no-responders answer, the server may or may
// not have stored the envelope. The caller backs off and counts an attempt, rather than
// resending on the next connection as it does ErrUnavailable.
//
// A Request that ran out of time went unanswered because the stream did not acknowledge the copy
// it was asked to store, which is the whole of a request's outcome: nobody else answers one,
// since no session subscribes to its agent subject (INFRA-771). Such a request is known to have
// left this process when its flush confirmed the publish; a flush that failed or timed out - a
// reconnecting or stalled connection still buffering the request - adds ErrPublishUnconfirmed
// with its own reason, since that request is not known to have left. One the server denied is
// ErrPublishDenied instead, as is one during which the server reported another error or the
// connection dropped, since either may have hidden its denial.
var ErrNotAcknowledged = errors.New("NATS did not acknowledge the publish")

// ErrNotCaptured is wrapped by the outcome of a window's PublishAsync of a topic the stream does
// not capture (StreamCaptures), answered before anything is sent. The window publishes only to the
// stream, whose acknowledgement answers for each envelope; a core forward goes through Request,
// whose receiver answers it. It is neither ErrRefused nor ErrUnavailable: the caller backs the
// envelope off as a failure of its own.
var ErrNotCaptured = errors.New("the stream does not capture the topic")

// ErrWindowDeadline is the outcome of a send of a window with a deadline (Client.WindowUntil) that
// would write at or past it: the deadline had passed when the send began, while its first send
// waited for a connection, or by the moment it would write. The stream holds nothing of such a
// send, which is answered before anything is sent. It is neither ErrUnavailable nor ErrRefused:
// the window's owner may no longer send at all, whatever the connection does.
var ErrWindowDeadline = errors.New("the window's deadline has passed")

// Sender sends envelopes without waiting for NATS's answers (Client.WindowUntil).
type Sender interface {
	PublishAsync(item contracts.Envelope) <-chan error
	PublishStoredAsync(subject string, item contracts.Envelope, msgID string) <-chan error
	Request(subject string, item contracts.Envelope, opts RequestOptions) <-chan error
	Probe(timeout time.Duration) error
}

// RequestOptions shapes one Request.
type RequestOptions struct {
	MsgID   string
	Timeout time.Duration
}

// WindowUntil returns a Sender whose sends all go out on one connection, or not at all. Its first
// send waits, within publishAcknowledgementTimeout on the client's window clock (WithWindowClock),
// for the client to have a connection, and pins the window to it. Every later send checks that
// connection first and answers ErrUnavailable at once, without sending, once it has been lost or
// has reconnected since (window.current), so a window does not go on sending across a connection it
// saw fail. That check reads no state of nats.go's and waits for no lock nats.go holds, which a
// reconnect's handshake and a write to a slow socket hold: it reads whether nats.go has reported
// the connection's life over (connLife).
//
// A window keeps no order of its own between its sends. Its answers come back in whatever order
// the server and the stream give them, and a JetStream publish NATS did not acknowledge may still
// be stored after sends made later. Order per (owner, destination) is the caller's: the outbox
// makes the next send of one owner to one destination only once the answer to the one before it
// is in (internal/dispatch/outbox, planChains and sendChains), so no two sends of one (owner,
// destination) are ever in flight on a window, and lets everything else proceed side by side.
//
// The pin's check comes before the write, and a reconnect can land between the two. That breaks no
// order: the envelope is then written on the reconnected connection, and its answer - the
// stream's acknowledgement of the copy it stored, of a publish or of a Request alike - comes on
// that connection and answers for it truly, as for any send made after the reconnect. An earlier
// send lost with the old connection is answered ErrUnavailable and sent again by its caller;
// since it is of another (owner, destination), the envelope that landed ahead of it is ahead of
// nothing it must follow.
//
// PublishAsync sends only to the stream, under the MsgId Publish would use: a topic the stream does
// not capture answers ErrNotCaptured, and a core forward goes through Request. An outcome decided
// before anything was sent is in the channel when PublishAsync returns: a refusal (ErrRefused),
// ErrNotCaptured, or ErrUnavailable. PublishAsync returns once nats.go's write of the message has
// returned, so the window writes in the order of its calls; the transport owner of the window's
// connection holds that write and the wait for its answer until each returns (Client.CaptureClose).
// Otherwise the answer is the stream's acknowledgement, within publishAcknowledgementTimeout (on
// WithPublishAcknowledgementClock, if set). A publish NATS does not acknowledge, or answers with no
// responders, is ErrNotAcknowledged while the window's connection stays current and ErrUnavailable
// once it does not.
//
// A window SenderWithin gives a stop also returns when that stop ends before the write returns. Its
// answer is then ErrUnacknowledged wrapping the stop's error, since the write may yet reach the
// stream, and the window refuses every later send with the stop's error, sending nothing; the
// write and its answer stay held by the connection's transport owner until they return, and a late
// answer reaches no caller.
//
// A Request is a send of the window too, pinned and refused by the same rules, and a Probe pins
// the window when nothing has yet (window.Request, window.Probe). The window's methods are safe to
// call from several goroutines at once.
//
// The window's sends never write at or past deadline, read again at each check so a deadline that
// moves on (a hold's renewal) is the one in force. A send checks it before anything else: a send
// past the deadline answers ErrWindowDeadline whatever else is wrong with its message, the answer
// on which a caller stops its batch and counts nothing, not a refusal it counts once per event
// (internal/dispatch/outbox's sendChains). Then come a send's own refusals, each before the wait
// for a connection: a Request with no message id, a subject NATS does not take, a topic the stream
// does not capture (PublishAsync, PublishStoredAsync), and last a message past the server's max
// payload, headers included (Client.checkSend). Its first send waits for a connection no later
// than the deadline, and every send checks it again once pinned, the last act before the write; a
// send that finds it passed at any of these answers ErrWindowDeadline, in the channel when the send
// returns, and sends nothing. A nil deadline is none. A Probe sends no envelope and does not check
// it.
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

	stopped error
}

// SenderWithin returns sender bounded by stop: a send of a window (Client.WindowUntil) whose write
// has not returned when stop ends answers at once, and the window refuses its later sends. A sender
// that is no window, or a stop that never ends, is returned as it is.
func SenderWithin(stop context.Context, sender Sender) Sender {
	if w, ok := sender.(*window); ok && stop.Done() != nil {
		return windowWithin{window: w, stop: stop}
	}
	return sender
}

type windowWithin struct {
	*window
	stop context.Context
}

func (w windowWithin) PublishAsync(item contracts.Envelope) <-chan error {
	return w.publish(w.stop, item.Topic, item, StoredMsgID(item))
}

func (w windowWithin) PublishStoredAsync(subject string, item contracts.Envelope, msgID string) <-chan error {
	return w.publish(w.stop, subject, item, msgID)
}

func (w windowWithin) Request(subject string, item contracts.Envelope, opts RequestOptions) <-chan error {
	return w.requestWithin(w.stop, subject, item, opts)
}

// PublishAsync uses the same message id as a publish of this envelope through the client, so
// repeated sends under a non-empty id on the same topic store one copy (StoredMsgID).
func (w *window) PublishAsync(item contracts.Envelope) <-chan error {
	return w.publish(context.Background(), item.Topic, item, StoredMsgID(item))
}

func (w *window) PublishStoredAsync(subject string, item contracts.Envelope, msgID string) <-chan error {
	return w.publish(context.Background(), subject, item, msgID)
}

func (w *window) publish(stop context.Context, subject string, item contracts.Envelope, msgID string) <-chan error {
	if err := w.refusedAfterStop(); err != nil {
		return answeredWith(err)
	}
	msg, err := w.prepare(stop, subject, item, msgID)
	if err != nil {
		return answeredWith(err)
	}
	return w.retained(stop, msg, func(gate *sendGate) (func() error, error) {
		if !gate.claim() {
			return nil, errSendAbandoned
		}
		return w.sendJetStream(msg)
	})
}

func answeredWith(err error) <-chan error {
	outcome := make(chan error, 1)
	outcome <- err
	return outcome
}

var errSendAbandoned = errors.New("bus: the window's sender stopped before this send was written")

type sendGate struct {
	mu        sync.Mutex
	claimed   bool
	abandoned bool
}

func (g *sendGate) claim() bool {
	if g == nil {
		return true
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.abandoned {
		return false
	}
	g.claimed = true
	return true
}

func (g *sendGate) abandon() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.claimed {
		g.abandoned = true
	}
}

func (w *window) retained(stop context.Context, msg *nats.Msg, write func(*sendGate) (func() error, error)) <-chan error {
	sending := retainRequest(context.Background(), w.conn)
	if sending.refused {
		return answeredWith(w.unsent(nats.ErrConnectionClosed, msg))
	}
	outcome := make(chan error, 1)
	if stop.Done() == nil {
		answer, err := write(nil)
		if err != nil {
			sending.returned()
			return answeredWith(err)
		}
		go func() {
			defer sending.returned()
			outcome <- answer()
		}()
		return outcome
	}
	type written struct {
		answer func() error
		err    error
	}
	gate := &sendGate{}
	writes := make(chan written, 1)
	go func() {
		defer sending.returned()
		answer, err := write(gate)
		writes <- written{answer: answer, err: err}
		if err == nil {
			outcome <- answer()
		}
	}()
	select {
	case got := <-writes:
		if got.err != nil {
			return answeredWith(got.err)
		}
		return outcome
	case <-stop.Done():
	}
	gate.abandon()
	select {
	case got := <-writes:
		if got.err != nil && !errors.Is(got.err, errSendAbandoned) {
			return answeredWith(got.err)
		}
		if got.err == nil {
			return outcome
		}
	default:
	}
	w.pinning.Lock()
	if w.stopped == nil {
		w.stopped = stop.Err()
	}
	w.pinning.Unlock()
	return answeredWith(fmt.Errorf("bus: %w: its write had not returned when its sender stopped: %w", ErrUnacknowledged, stop.Err()))
}

func (w *window) refusedAfterStop() error {
	w.pinning.Lock()
	defer w.pinning.Unlock()
	if w.stopped == nil {
		return nil
	}
	return fmt.Errorf("bus: the window sends nothing after a write its sender stopped waiting for: %w", w.stopped)
}

func (w *window) prepare(stop context.Context, subject string, item contracts.Envelope, msgID string) (*nats.Msg, error) {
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
	if err := w.client.checkSend(context.Background(), msg); err != nil {
		return nil, err
	}
	if err := w.pinToSend(stop); err != nil {
		return nil, err
	}
	return msg, nil
}

func (w *window) pin(stop context.Context, wait time.Duration) error {
	w.pinning.Lock()
	pinned := w.life != nil
	w.pinning.Unlock()
	if !pinned {
		if err := w.pinFirst(stop, wait); err != nil {
			return err
		}
	}
	if !w.current() {
		return fmt.Errorf("bus: %w: the window's connection was lost or reconnected since its first send", ErrUnavailable)
	}
	return nil
}

func (w *window) pinFirst(stop context.Context, wait time.Duration) error {
	ctx, cancel := w.client.windowTime().WithTimeout(stop, wait)
	defer cancel()
	if entered := w.connectionWaitEntered.Load(); entered != nil {
		(*entered)()
	}
	unpinned := func(err error) error {
		if stop.Err() != nil {
			return fmt.Errorf("bus: the window's sender stopped before the window pinned a connection: %w", stop.Err())
		}
		return fmt.Errorf("bus: %w: %w", ErrUnavailable, err)
	}
	for {
		if err := w.client.ensureConnWithContext(ctx); err != nil {
			return unpinned(err)
		}
		w.client.mu.Lock()
		conn, js := w.client.Conn, w.client.js
		w.client.mu.Unlock()
		read, answered := readWithin(ctx, conn, func() pinRead { return w.readPin(conn) })
		if !answered {
			return unpinned(ctx.Err())
		}
		if !read.pinned {
			continue
		}
		w.pinning.Lock()
		if w.life == nil {
			w.conn, w.js, w.life = conn, js, read.life
		}
		w.pinning.Unlock()
		return nil
	}
}

type pinRead struct {
	life   <-chan struct{}
	pinned bool
}

func (w *window) readPin(conn *nats.Conn) pinRead {
	life := lifeOf(conn)
	ch := life.current()
	if !conn.IsConnected() {
		return pinRead{}
	}
	if connected := w.afterConnected.Load(); connected != nil {
		(*connected)()
	}
	count := conn.Stats().Reconnects
	if read := w.pinCountRead.Load(); read != nil {
		(*read)()
	}
	life.settle()
	if !life.pinIf(ch, count) {
		return pinRead{}
	}
	return pinRead{life: ch, pinned: true}
}

func (w *window) expired() error {
	if w.deadline != nil && !w.client.windowTime().Now().Before(w.deadline()) {
		return fmt.Errorf("bus: %w", ErrWindowDeadline)
	}
	return nil
}

func (w *window) pinToSend(stop context.Context) error {
	if w.deadline == nil {
		return w.pin(stop, publishAcknowledgementTimeout)
	}
	remaining := w.deadline().Sub(w.client.windowTime().Now())
	if remaining <= 0 {
		return fmt.Errorf("bus: %w", ErrWindowDeadline)
	}
	pinned := w.pin(stop, min(publishAcknowledgementTimeout, remaining))
	if err := w.expired(); err != nil {
		return err
	}
	return pinned
}

func (c *Client) windowTime() clock.Clock {
	return cmp.Or(c.windowClock, clock.Real())
}

// ConnLockWait is how long a caller that holds a lock of its own, or that something holding one
// waits for, waits for a call to NATS before it takes nats.go's connection lock as held by a
// reconnect. nats.go holds that lock for microseconds to write or read a frame, and for a whole
// reconnect attempt, the dial and the handshake (v1.55.0 doReconnect, nats.go:3554-3581), up to the
// attempt's connect timeout (connectTimeout), or the hub's authorization timeout while its auth
// service holds the CONNECT. A call kept waiting longer is answered as a reconnect in progress: an
// intake's stop goes on without it (internal/dispatch/delivery), and a read of a connection's state
// that a caller's ctx bounds is answered as one once ctx has ended too (readStatusWithin or
// readWithin). A loaded box, or a write, can keep such a call waiting this long on a connection
// nats.go never lost, so the status read under a caller's lock (upWithinLockWait, ConnectionUp)
// then uses what nats.go last reported rather than assuming a reconnect: nats.go reports the
// reconnect before its attempt takes the lock.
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

// Request publishes item's encoding to subject over core NATS on the window's connection. It
// subscribes a reply inbox first, then sends with Nats-Expected-Stream set to Stream and Nats-Msg-Id
// set to opts.MsgID. An empty msg ID is refused as ErrNoForwardMsgID before anything is sent. The
// request is pinned and refused as a send of the window is: a subject NATS would not accept answers
// ErrRefused, and a window whose connection was lost or reconnected answers ErrUnavailable, both in
// the channel when Request returns, before anything is sent. So does a read of the connection's
// state before the send that has not answered by the request's deadline, or by the window's
// (observeToSend): ErrUnavailable named the ErrReconnecting it is taken for, or ErrWindowDeadline.
// A SenderWithin stop can end the wait for the subscription or send as it can the wait for an
// async publish's write: the same uncertain answer and refusal of every later send.
// Otherwise the channel receives:
//
//   - nil on Stream's acknowledgement of a copy it holds, at a sequence and without an error,
//     a duplicate's included (requestOutcome). No receiver answers the request. A reply that is
//     neither a JetStream acknowledgement nor a refusal is passed over and the wait goes on:
//     the server's no-responders answer and ordinary replies from subscribers;
//   - an error naming Stream when the server refuses Nats-Expected-Stream or another stream
//     acknowledges the copy. Any other acknowledgement error settles the request as that error,
//     a full stream's as ErrStreamFull (streamFull). These replies do not wrap ErrNotAcknowledged
//     or wait out opts.Timeout;
//   - ErrPublishDenied when the server denied the publish: the request's flush shows it
//     (confirmFlushed), or, when a violation of another subject hid it there, the violation the
//     connection recorded under this subject does (deniedPublish). The flush runs beside the wait
//     for the answer, not ahead of it, so an acknowledgement that lands first answers the
//     request while the flush is still out; the record is read on the wait's own goroutine, when
//     a flush that could not confirm the publish comes back and once more before the timeout is
//     answered;
//   - ErrUnavailable once the window's connection is lost or reconnects before an answer, whether
//     the loss came before the flush, during it, or after it: the moment connLife ends the life
//     the window pinned, whether or not the client has heard of the loss yet (lifeEnded);
//   - when the stream did not acknowledge the copy within opts.Timeout on a connection that
//     stayed current, an error wrapping ErrNotAcknowledged, and ErrPublishUnconfirmed with the
//     flush's own reason when the flush failed or could not confirm the publish.
//
// Its inbox is unsubscribed once the outcome is decided.
func (w *window) Request(subject string, item contracts.Envelope, opts RequestOptions) <-chan error {
	return w.requestWithin(context.Background(), subject, item, opts)
}

func (w *window) requestWithin(stop context.Context, subject string, item contracts.Envelope, opts RequestOptions) <-chan error {
	if err := w.refusedAfterStop(); err != nil {
		return answeredWith(err)
	}
	msg, err := w.prepareRequest(stop, subject, item, opts)
	if err != nil {
		return answeredWith(err)
	}
	return w.retained(stop, msg, func(gate *sendGate) (func() error, error) { return w.sendRequest(subject, msg, opts, gate) })
}

func (w *window) request(subject string, item contracts.Envelope, opts RequestOptions) (func() error, error) {
	msg, err := w.prepareRequest(context.Background(), subject, item, opts)
	if err != nil {
		return nil, err
	}
	return w.sendRequest(subject, msg, opts, nil)
}

func (w *window) prepareRequest(stop context.Context, subject string, item contracts.Envelope, opts RequestOptions) (*nats.Msg, error) {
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
	if err := w.client.checkSend(context.Background(), msg); err != nil {
		return nil, err
	}
	if err := w.pinToSend(stop); err != nil {
		return nil, err
	}
	return msg, nil
}

func (w *window) sendRequest(subject string, msg *nats.Msg, opts RequestOptions, gate *sendGate) (func() error, error) {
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
		endReplies(context.Background(), w.conn, inboxSub, false)
		return nil, err
	}
	signal := w.client.refusalSignal()
	sentAt := time.Now()
	if !gate.claim() {
		endReplies(context.Background(), w.conn, inboxSub, false)
		return nil, errSendAbandoned
	}
	if err := w.conn.PublishMsg(msg); err != nil {
		endReplies(context.Background(), w.conn, inboxSub, false)
		return nil, w.unsent(err, msg)
	}
	return func() error {
		replied := false
		defer func() { endReplies(context.Background(), w.conn, inboxSub, replied && w.current()) }()
		var ackWait context.Context
		if w.client.customAcknowledgementClock() {
			var cancel context.CancelFunc
			ackWait, cancel = w.client.publishAcknowledgementClock.WithTimeout(context.Background(), timeout)
			defer cancel()
		}
		flushed := make(chan error, 1)
		flushing := retainRequest(context.Background(), w.conn)
		if flushing.refused {
			flushed <- nats.ErrConnectionClosed
		} else {
			go func() {
				defer flushing.returned()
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
		}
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

// Probe pins the window to the client's connection when nothing has yet, waiting up to timeout
// for one on the window clock (WithWindowClock), and flushes that connection within timeout
// (probeFlush). A flush that fails or runs out of time, and a connection lost or reconnected
// since the window pinned it, answer an error wrapping ErrUnavailable. After a window whose sends
// NATS did not acknowledge, it tells a connection that is gone or silent from one whose server
// still answers.
func (w *window) Probe(timeout time.Duration) error {
	if err := w.pin(context.Background(), timeout); err != nil {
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
	ok, failed, ended := future.Ok(), future.Err(), w.lifeEnded()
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
		case <-ended:
			select {
			case <-ok:
				return nil
			case err := <-failed:
				return failure(err)
			default:
				return failure(nats.ErrConnectionClosed)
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
