package bus

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/synadia-io/orbit.go/jetstreamext"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
)

const publishAcknowledgementTimeout = 5 * time.Second

// ErrUnavailable is wrapped by the outcome of a window's send that NATS did not take because of
// the connection rather than the envelope: the client had no connection within the publish window,
// the window's connection had been lost or had reconnected since its first send (so the window
// sent nothing), or the connection was lost or reconnected after the envelope was sent and before
// NATS answered it, or failed nats.go's write of it, so whether it landed is unknown. Where
// nothing was sent, ErrUnsent wraps it too. NATS giving no answer on a connection that stayed
// current is ErrNotAcknowledged instead. Sending it again is safe: a JetStream publish and a
// Request under a MsgId are stored once by the stream, and the receiver of a Request drops a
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
// send, which is answered, wrapped in ErrUnsent, before anything is sent. It is neither
// ErrUnavailable nor ErrRefused: the window's owner may no longer send at all, whatever the
// connection does.
var ErrWindowDeadline = errors.New("the window's deadline has passed")

// ErrWindowStopped answers each single send and request of a window that had no answer when the
// window stopped, and, wrapped in ErrUnsent, each send asked of it after and each refused before
// its write once it stopped; a fast batch's items take it where the window stopped before their
// batch ended, wrapped in ErrUnsent for an item the batch never handed off (BatchSends). Nothing of
// such a send is known to be stored, and nothing was sent after the stop.
var ErrWindowStopped = errors.New("bus: the window stopped before this send's answer")

// ErrUnsent marks an answer whose send the bus never handed to NATS, so it is on no stream: an
// item of a fast batch that ended before the item's turn, a send the window refused before it
// called nats.go (its stop, its deadline, its fence, a connection it could not pin or that was lost
// since), or a send nats.go refused before it took the message into its buffer, whatever nats.go's
// error. It wraps the cause. A send's own refusal, such as ErrRefused, ErrTooLarge or
// ErrNotCaptured, does not take it, nor does an answer after nats.go took the message, a write of
// the message that failed among them.
var ErrUnsent = errors.New("bus: nothing of this send was handed to NATS")

// ErrReplyPathShut is the fence's refusal of a send, answered wrapped in ErrUnsent with nothing
// sent. It wraps ErrUnavailable.
var ErrReplyPathShut = fmt.Errorf("%w: the reply path is not confirmed", ErrUnavailable)

// Sender sends envelopes without waiting for NATS's answers (Client.WindowUntil).
type Sender interface {
	BatchRefusals(items []contracts.Envelope) (refusals []error, window error)
	PublishBatchAsync(ctx context.Context, items []contracts.Envelope) BatchSends
	PublishAsync(item contracts.Envelope) <-chan error
	PublishStoredAsync(subject string, item contracts.Envelope, msgID string, identity *KeptCopyIdentity) <-chan error
	Request(subject string, item contracts.Envelope, opts RequestOptions) <-chan error
	Probe(timeout time.Duration) error
	AcknowledgedAt(answer <-chan error) time.Time
	// Stop ends the window: every later publish, request and batch is refused with ErrUnsent
	// wrapping ErrWindowStopped. Each fast batch the window started hands off nothing more and
	// ends; once it has ended, each of its items without an answer before the call answers
	// ErrWindowStopped where the batch handed it off, and ErrUnsent wrapping ErrWindowStopped where
	// it never did, whatever the batch read after the call: its outcome keeps that, for counting.
	// Then every other answer not given before the call is ErrWindowStopped, wrapped in ErrUnsent
	// for a send refused before its write. Stop returns once each batch has given its answers and
	// each send already past its stop check has made its write, however long those take. Probe still
	// answers as the connection does. Stop may be called more than once: a call after the first has
	// returned returns at once.
	Stop()
}

// RequestOptions shapes one Request. LaterCopy says that the message is a copy of one the stream holds
// already, which left the room that this copy may use (native.OriginHeaderRoomBytes).
type RequestOptions struct {
	MsgID     string
	Timeout   time.Duration
	KeptCopy  *KeptCopyIdentity
	LaterCopy bool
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
// be stored after sends made later. Order per (owner, destination) is the caller's: outside a fast
// batch, the outbox makes the next send of one owner to one destination only once the answer to
// the one before it is in (internal/dispatch/outbox, planChains and sendChains), and lets
// everything else proceed side by side. So only a fast batch has several sends of one (owner,
// destination) in flight on a window, and the stream keeps their order.
//
// PublishBatchAsync sends one fast batch: the stream stores its envelopes in order and never
// past a missing message. Its outcome names the prefix covered by the stream's answers.
// The caller keeps only one batch of a lane in flight, including any resend of its uncovered
// suffix, so a later batch cannot overtake it.
//
// The pin's check comes before the write, and a reconnect can land between the two. That breaks no
// order: the envelope is then written on the reconnected connection, and its answer - the
// stream's acknowledgement of the copy it stored, of a publish or of a Request alike - comes on
// that connection and answers for it truly, as for any send made after the reconnect. An earlier
// send lost with the old connection is answered ErrUnavailable and sent again by its caller. It is
// of another (owner, destination), so the envelope that landed ahead of it is ahead of nothing it
// must follow, or an earlier message of the same fast batch, past whose loss the stream stores
// nothing.
//
// PublishAsync sends only to the stream, under the MsgId Publish would use: a topic the stream does
// not capture answers ErrNotCaptured, and a core forward goes through Request. An outcome decided
// before anything was sent is in the channel when PublishAsync returns: the message's own refusal
// (ErrRefused, ErrTooLarge), ErrNotCaptured, or a refusal wrapped in ErrUnsent. Otherwise the
// answer is the stream's acknowledgement, within publishAcknowledgementTimeout (on
// WithPublishAcknowledgementClock, if set). A publish NATS does not acknowledge, or answers with
// no responders, is ErrNotAcknowledged while the window's connection stays current and
// ErrUnavailable once it does not.
//
// A Request is a send of the window too, pinned and refused by the same rules, and a Probe pins
// the window when nothing has yet (window.Request, window.Probe). The window's methods are safe to
// call from several goroutines at once.
//
// The window's sends never write at or past deadline, read again at each check so a deadline that
// moves on (a hold's renewal) is the one in force. A send checks it before anything else but the
// window's stop (window.Stop), whose ErrWindowStopped is in the channel when the send returns: a
// send past the deadline answers ErrWindowDeadline whatever else is wrong with its message, the
// answer on which a caller stops its batch and counts nothing, not a refusal it counts once per
// event (internal/dispatch/outbox's sendChains). Next comes the loss of the connection the window
// pinned, again whatever else is wrong with the message: the next connection's server may take a
// size this one's refuses, so the caller sends the message again rather than count it refused for
// good (window.pinLost). Then come a send's own refusals, each before the wait for a connection:
// a Request with no message id, a subject NATS does not take or one past 4,032 bytes, a topic the
// stream does not capture (PublishAsync, PublishStoredAsync), a kept copy whose coordinates are
// invalid, or missing where its lane needs them (ErrInvalidKeptIdentity), then,
// on the message built, a protocol line the server would close the connection for: past its 4,096
// bytes with the reply the send carries (a publish's acknowledgement inbox, a Request's own inbox)
// and the decimal digits of the message's own sizes. Last comes a message past the max payload,
// headers included, or a header block past JetStream's 65,535 bytes. The max payload is
// the client's limit until the window pins its connection, then the limit the
// window read on that connection, to which it holds the send that pinned it and each later one
// (window.pinFitting). A copy for one session or for a role's kept lane, in a fast batch too, must
// leave native.OriginHeaderRoomBytes of that limit free, unless it is a later copy
// (RequestOptions.LaterCopy). A message refused there once the pinned connection has ended answers
// that loss instead: the limit read may be the next connection's.
// Its first send waits for a connection no later than the deadline, and every send checks it again
// once pinned, the last act before the write; a send that finds it passed at any of these answers
// ErrWindowDeadline, in the channel when the send returns, and sends nothing. A nil deadline is
// none. A Probe sends no envelope and does not check it.
//
// Each refusal of a send by the window rather than by its message, before the write, is wrapped in
// ErrUnsent: its stop, its deadline, its fence, and a connection it could not pin or that was lost
// since. So is every error nats.go's publish returns before it takes the message into its buffer,
// whatever it says: a connection closed, draining or reconnecting, a reply subscription nats.go
// could not make and a server that takes no headers among them. Nothing of such a send was handed
// to NATS. A send's own refusal (ErrRefused, ErrTooLarge, ErrNotCaptured, ErrNoForwardMsgID) is
// not wrapped, nor is any answer after the write. When nats.go's publish returns a *net.OpError
// from writing to the connection, part of the message can have gone, so the send answers
// ErrUnavailable without ErrUnsent, as one whose connection was lost after its write.
func (c *Client) WindowUntil(deadline func() time.Time) Sender {
	return c.fencedWindowUntil(deadline, nil)
}

// fencedWindowUntil is WindowUntil with a fence (window.fence): window.send and window.request ask
// it after the pin and the window's own checks, then check the deadline once more immediately
// before the write, and publishBatch asks it once before its first message; a fence that answers
// false refuses the send with ErrUnsent wrapping ErrReplyPathShut and nothing sent, and
// BatchRefusals answers it so as the window's refusal. Probe asks nothing. WindowUntil leaves the
// fence nil, and a nil fence asks nothing.
func (c *Client) fencedWindowUntil(deadline func() time.Time, fence func() bool) *window {
	return &window{client: c, deadline: deadline, fence: fence, newFastPublisher: newOrbitFastPublisher}
}

type window struct {
	client           *Client
	deadline         func() time.Time
	fence            func() bool
	sharedInbox      bool
	answers          answerBook
	newFastPublisher func(jetstream.JetStream, ...jetstreamext.FastPublisherOpt) (fastPublisher, error)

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
	beforeRefusal         atomic.Pointer[func()]
	beforeRefusalEnqueue  atomic.Pointer[func()]
	payloadMu             sync.Mutex
	payloadKnown          bool
	payloadMax            int64
	batchGateMu           sync.Mutex
	batchGateSet          bool
	batchGateErr          error
	batchGateRead         uint64
}

// PublishAsync uses the same message id as a publish of this envelope through the client, so
// repeated sends under a non-empty id on the same topic store one copy (StoredMsgID).
func (w *window) PublishAsync(item contracts.Envelope) <-chan error {
	return w.stored(w.send(item.Topic, item, StoredMsgID(item), nil))
}

func (w *window) PublishStoredAsync(subject string, item contracts.Envelope, msgID string, identity *KeptCopyIdentity) <-chan error {
	sent, refusal := w.send(subject, item, msgID, identity)
	if refusal != nil || identity == nil {
		return w.stored(sent, refusal)
	}
	return w.answered(func() (time.Time, error) { return w.keep(subject, item, *identity, sent) }, nil)
}

func (w *window) keep(subject string, item contracts.Envelope, identity KeptCopyIdentity, sent sendOutcome) (time.Time, error) {
	var read time.Time
	_, err := StoreKeptCopy(identity, func(next KeptCopyIdentity) (StoredAck, error) {
		if next != identity {
			var refusal error
			if sent, refusal = w.send(subject, item, next.LogicalID(), &next); refusal != nil {
				return StoredAck{}, refusal
			}
		}
		var ack StoredAck
		var err error
		ack, read, err = sent()
		return ack, err
	}, func(seq uint64) (bool, error) {
		ctx, cancel := w.client.windowTime().WithTimeout(context.Background(), publishAcknowledgementTimeout)
		defer cancel()
		held, err := w.client.keptCopyStands(ctx, identity.Role, seq)
		if err != nil {
			return false, fmt.Errorf("bus: %w: %w", ErrNotAcknowledged, err)
		}
		return held, nil
	})
	return read, err
}

type sendOutcome func() (ack StoredAck, read time.Time, err error)

func (w *window) stored(sent sendOutcome, refusal error) <-chan error {
	return w.answered(func() (time.Time, error) {
		_, read, err := sent()
		return read, err
	}, refusal)
}

// AcknowledgedAt is when the window read the stream's acknowledgement that answer, a channel one of
// its own sends returned, gives as nil, on the window clock (WithWindowClock): for an item of a fast
// batch, the answer that covered the item. It is zero for every other answer and before one is given,
// and it stays readable once the window has stopped.
func (w *window) AcknowledgedAt(answer <-chan error) time.Time {
	return w.answers.acknowledgedAt(answer)
}

// Stop ends the window: every send asked after it is refused with ErrUnsent wrapping
// ErrWindowStopped, answered at once with nothing sent. It ends each fast batch the window
// started, which reads the stop before each hand-off, and waits for it to end and give its items
// their answers: no answer the batch reads after the call decides an item, so each item not
// covered before the call answers ErrWindowStopped where the batch handed it off, wrapped in
// ErrUnsent where it never did. It waits too for each single send and request that passed its stop
// check before the call to make its write, so nothing of the window is written after it returns.
// Then every answer of a single send or request not given before the call is ErrWindowStopped,
// wrapped in ErrUnsent for one refused before its write, and an answer that comes after the call
// is dropped. No time bounds these waits. Probe still answers as the connection does.
func (w *window) Stop() {
	w.answers.stop()
}

func (w *window) closed() error {
	if w.answers.isStopped() {
		return ErrWindowStopped
	}
	return w.fenced()
}

func (w *window) fenced() error {
	if w.fence != nil && !w.fence() {
		return ErrReplyPathShut
	}
	return nil
}

func (w *window) admit() (written func(), err error) {
	written, open := w.answers.write()
	if !open {
		return nil, ErrWindowStopped
	}
	if err := w.fenced(); err != nil {
		written()
		return nil, err
	}
	if err := w.expired(); err != nil {
		written()
		return nil, err
	}
	return written, nil
}

type sendAnswer func() (read time.Time, err error)

func (w *window) answered(answer sendAnswer, refusal error) <-chan error {
	if refusal != nil {
		if before := w.beforeRefusal.Load(); before != nil {
			(*before)()
		}
		return w.answers.refuse(refusal, w.beforeRefusalEnqueue.Load())
	}
	slot := w.answers.slot()
	go func() { slot.give(answer()) }()
	return slot.answer
}

func unsentBy(cause error) error {
	return fmt.Errorf("%w: %w", ErrUnsent, cause)
}

func (w *window) send(subject string, item contracts.Envelope, msgID string, identity *KeptCopyIdentity) (sendOutcome, error) {
	msg, err := w.sendMessage(subject, item, msgID, identity)
	if err != nil {
		return nil, err
	}
	if err := w.pinFitting(msg, false); err != nil {
		return nil, err
	}
	return w.writeMessage(msg)
}

func (w *window) sendMessage(subject string, item contracts.Envelope, msgID string, identity *KeptCopyIdentity) (*nats.Msg, error) {
	if w.answers.isStopped() {
		return nil, unsentBy(ErrWindowStopped)
	}
	if err := w.expired(); err != nil {
		return nil, unsentBy(err)
	}
	if err := w.pinLost(); err != nil {
		return nil, unsentBy(err)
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
	header, err := w.client.envelopeHeader(subject, item, msgID, identity, windowHeader())
	if err != nil {
		return nil, err
	}
	msg := &nats.Msg{Subject: subject, Data: data, Header: header}
	if err := w.client.lineFits(msg, asyncReply); err != nil {
		return nil, err
	}
	return msg, nil
}

func (w *window) writeMessage(msg *nats.Msg) (sendOutcome, error) {
	written, err := w.admit()
	if err != nil {
		return nil, unsentBy(err)
	}
	defer written()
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
	return w.pinLost()
}

func (w *window) pinLost() error {
	if w.current() {
		return nil
	}
	return fmt.Errorf("bus: %w: the window's connection was lost or reconnected since its first send", ErrUnavailable)
}

func (w *window) pinFirst(wait time.Duration) error {
	ctx, cancel := w.client.windowTime().WithTimeout(context.Background(), wait)
	defer cancel()
	if entered := w.connectionWaitEntered.Load(); entered != nil {
		(*entered)()
	}
	afterConnected := func() {
		if connected := w.afterConnected.Load(); connected != nil {
			(*connected)()
		}
	}
	countRead := func() {
		if read := w.pinCountRead.Load(); read != nil {
			(*read)()
		}
	}
	got, _, err := Bounded(ctx, nil, func() (pinnedLife, error) {
		return w.client.pinLife(ctx, afterConnected, countRead)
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

// pinnedLife is the client's connection pinned to one of its lives, as a window pins it.
type pinnedLife struct {
	conn  *nats.Conn
	js    nats.JetStreamContext
	life  <-chan struct{}
	lives *connLife
}

// pinLife waits within ctx for the client's connection (ensureConnWithContext, redialing a closed
// one), reads the current life of it (lifeOf), skips a connection not yet connected, settles the
// life and pins it with pinIf, looping until a pin holds. afterConnected runs once the connection
// reads connected and countRead once its reconnect count is read, each when non-nil.
func (c *Client) pinLife(ctx context.Context, afterConnected, countRead func()) (pinnedLife, error) {
	for {
		if err := c.ensureConnWithContext(ctx); err != nil {
			return pinnedLife{}, err
		}
		c.mu.Lock()
		pinned := pinnedLife{conn: c.Conn, js: c.js}
		c.mu.Unlock()
		life := lifeOf(pinned.conn)
		ch := life.current()
		if !pinned.conn.IsConnected() {
			continue
		}
		if afterConnected != nil {
			afterConnected()
		}
		count := pinned.conn.Stats().Reconnects
		if countRead != nil {
			countRead()
		}
		life.settle()
		if !life.pinIf(ch, count) {
			continue
		}
		pinned.life, pinned.lives = ch, life
		return pinned, nil
	}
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

// ConnLockWait is how long a caller that holds a lock of its own, or that something holding one
// waits for, waits for a call to NATS before it takes nats.go's connection lock as held by a
// reconnect. nats.go holds that lock for microseconds to write or read a frame, and for a whole
// reconnect attempt, the dial and the handshake (v1.55.0 doReconnect, nats.go:3554-3581), up to the
// attempt's connect timeout (connectTimeout), or the hub's authorization timeout while its auth
// service holds the CONNECT. A call kept waiting longer is answered as a reconnect in progress: an
// intake's stop goes on without it (internal/dispatch/delivery), and a read of a connection's state
// that a caller's ctx bounds is answered as one once ctx has ended too (readWithin). A loaded box,
// or a write, can keep such a call waiting this long on a connection nats.go never lost, so the
// read a request under a caller's lock makes of the connection's status (upWithinLockWait,
// ConnectionUp) answers then from what nats.go last reported of the connection rather than as a
// reconnect: nats.go reports a reconnect before its attempt takes the lock.
const ConnLockWait = 100 * time.Millisecond

func (w *window) current() bool {
	return lifeCurrent(w.lifeEnded())
}

func (w *window) lifeEnded() <-chan struct{} {
	w.pinning.Lock()
	defer w.pinning.Unlock()
	return w.life
}

func windowHeader() nats.Header {
	return nats.Header{nats.ExpectedStreamHdr: []string{Stream}}
}

func (w *window) sendJetStream(msg *nats.Msg) (sendOutcome, error) {
	signal := w.client.refusalSignal()
	sentAt := time.Now()
	future, err := w.js.PublishMsgAsync(msg)
	if err != nil {
		answer, refusal := w.publishFailed(err, msg)
		if refusal != nil {
			return nil, refusal
		}
		return func() (StoredAck, time.Time, error) {
			read, err := answer()
			return StoredAck{}, read, err
		}, nil
	}
	return func() (StoredAck, time.Time, error) { return w.acknowledged(future, msg.Subject, sentAt, signal) }, nil
}

const requestReplies = 4

// Request publishes item's encoding to subject over core NATS on the window's connection. It
// subscribes a reply inbox first, then sends with Nats-Expected-Stream set to Stream and Nats-Msg-Id
// set to the physical ID derived from opts.MsgID. An empty logical ID is refused as
// ErrNoForwardMsgID before anything is sent. The request is pinned and refused as a send of the
// window is: a subject NATS would not accept answers ErrRefused, and a window whose connection was
// lost or reconnected answers ErrUnavailable wrapped in ErrUnsent, both in the channel when Request
// returns, before anything is sent. So does a read of the connection's state before the send that
// has not answered by the request's deadline, or by the window's (observeToSend): ErrUnavailable
// named the ErrReconnecting it is taken for, or ErrWindowDeadline, each wrapped in ErrUnsent. So
// does nats.go's refusal of the reply inbox's subscription or of the publish before it takes the
// request, wrapped in ErrUnsent.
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
//     the window pinned, whether or not the client has heard of the loss yet (lifeEnded), and
//     at once where nats.go's write of the request failed (WindowUntil);
//   - when the stream did not acknowledge the copy within opts.Timeout on a connection that
//     stayed current, an error wrapping ErrNotAcknowledged, and ErrPublishUnconfirmed with the
//     flush's own reason when the flush failed or could not confirm the publish.
//
// Its inbox is unsubscribed once the outcome is decided.
func (w *window) Request(subject string, item contracts.Envelope, opts RequestOptions) <-chan error {
	return w.answered(w.request(subject, item, opts))
}

func (w *window) request(subject string, item contracts.Envelope, opts RequestOptions) (sendAnswer, error) {
	if w.answers.isStopped() {
		return nil, unsentBy(ErrWindowStopped)
	}
	if err := w.expired(); err != nil {
		return nil, unsentBy(err)
	}
	if err := w.pinLost(); err != nil {
		return nil, unsentBy(err)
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
	header, err := w.client.envelopeHeader(subject, item, opts.MsgID, opts.KeptCopy, windowHeader())
	if err != nil {
		return nil, err
	}
	msg := &nats.Msg{Subject: subject, Data: data, Header: header}
	if err := w.client.lineFits(msg, inboxReply); err != nil {
		return nil, err
	}
	if err := w.pinFitting(msg, opts.LaterCopy); err != nil {
		return nil, err
	}
	ended := w.lifeEnded()
	msg.Reply = w.conn.NewInbox()
	replies := make(chan *nats.Msg, requestReplies)
	inboxSub, err := w.conn.ChanSubscribe(msg.Reply, replies)
	if err != nil {
		return nil, unsentBy(w.publishRefusal(err, msg))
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
		return nil, unsentBy(err)
	}
	written, err := w.admit()
	if err != nil {
		endReplies(inboxSub, false)
		return nil, unsentBy(err)
	}
	signal := w.client.refusalSignal()
	sentAt := time.Now()
	err = w.conn.PublishMsg(msg)
	written()
	if err != nil {
		endReplies(inboxSub, false)
		return w.publishFailed(err, msg)
	}
	var read time.Time
	settle := func() error {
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
			w.client.beforeRequestFlushForTest()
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
				reply := <-replies
				read = w.client.windowTime().Now()
				if settled, err := requestOutcome(subject, reply); settled {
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
		var acknowledgementDue <-chan struct{}
		if ackWait != nil {
			acknowledgementDue = ackWait.Done()
		} else {
			timer := time.NewTimer(time.Until(deadline))
			defer timer.Stop()
			expired = timer.C
		}
		expired, flushHook := w.client.requestExpiryForTest(deadline, expired)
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
			w.client.beforeRequestWaitForTest(ended)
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
				flushHook.settledForTest()
			case reply := <-replies:
				read = w.client.windowTime().Now()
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
	}
	return func() (time.Time, error) {
		err := settle()
		return read, err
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
	if err := w.pin(timeout); err != nil {
		return err
	}
	if err := w.probeFlush(timeout); err != nil {
		return fmt.Errorf("bus: %w: the flush probe failed: %w", ErrUnavailable, err)
	}
	return w.pinLost()
}

func (w *window) probeFlush(timeout time.Duration) error {
	return w.client.flushWithin(context.Background(), w.conn, timeout)
}

var expectedStreamMismatch = &nats.APIError{ErrorCode: 10060}

func (w *window) acknowledged(future nats.PubAckFuture, topic string, sentAt time.Time, signal <-chan struct{}) (StoredAck, time.Time, error) {
	var expired <-chan struct{}
	if w.client.customAcknowledgementClock() {
		ctx, cancel := w.client.publishAcknowledgementClock.WithTimeout(context.Background(), publishAcknowledgementTimeout)
		defer cancel()
		expired = ctx.Done()
	}
	ok, failed := future.Ok(), future.Err()
	failure := func(err error) (StoredAck, time.Time, error) {
		if denied := w.client.deniedPublish(topic, sentAt); denied != nil {
			return StoredAck{}, time.Time{}, denied
		}
		if !w.current() || errors.Is(err, nats.ErrDisconnected) {
			return StoredAck{}, time.Time{}, fmt.Errorf("bus: %w: %w", ErrUnavailable, err)
		}
		if errors.Is(err, expectedStreamMismatch) {
			return StoredAck{}, time.Time{}, fmt.Errorf("bus: %w: expected stream %q: %w", ErrNotAcknowledged, Stream, err)
		}
		if errors.Is(err, nats.ErrAsyncPublishTimeout) || errors.Is(err, nats.ErrNoResponders) {
			return StoredAck{}, time.Time{}, fmt.Errorf("bus: %w: %w", ErrNotAcknowledged, err)
		}
		return StoredAck{}, time.Time{}, streamFull(err)
	}
	stored := func(ack *nats.PubAck) (StoredAck, time.Time, error) {
		read := w.client.windowTime().Now()
		w.client.observeAcknowledgedSend(time.Since(sentAt))
		return StoredAck{Sequence: ack.Sequence, Duplicate: ack.Duplicate}, read, nil
	}
	for {
		select {
		case ack := <-ok:
			return stored(ack)
		case err := <-failed:
			return failure(err)
		case <-expired:
			select {
			case ack := <-ok:
				return stored(ack)
			case err := <-failed:
				return failure(err)
			default:
				return failure(nats.ErrAsyncPublishTimeout)
			}
		case <-signal:
			signal = w.client.refusalSignal()
			if denied := w.client.deniedPublish(topic, sentAt); denied != nil {
				return StoredAck{}, time.Time{}, denied
			}
		}
	}
}

func (w *window) publishFailed(err error, msg *nats.Msg) (sendAnswer, error) {
	refusal := w.publishRefusal(err, msg)
	switch {
	case writeFailed(err):
		return func() (time.Time, error) { return time.Time{}, refusal }, nil
	case errors.Is(refusal, ErrTooLarge):
		return nil, refusal
	}
	return nil, unsentBy(refusal)
}

func (w *window) publishRefusal(err error, msg *nats.Msg) error {
	if !w.current() || writeFailed(err) || errors.Is(err, nats.ErrConnectionClosed) ||
		errors.Is(err, nats.ErrConnectionDraining) || errors.Is(err, nats.ErrConnectionReconnecting) ||
		errors.Is(err, nats.ErrReconnectBufExceeded) || errors.Is(err, nats.ErrTooManyStalledMsgs) {
		return Reconnecting(fmt.Errorf("bus: %w: %w", ErrUnavailable, err))
	}
	return w.client.refused(err, msg)
}

func writeFailed(err error) bool {
	var write *net.OpError
	return errors.As(err, &write)
}
