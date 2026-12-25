// A durable pull a service runs a handler over: Consume binds an existing pull durable of a stream
// the caller names, pulls one message at a time, runs the handler on each and sends the outcome
// the handler answers (Done, Retry, Poison), until Stop. The catch-up service consumes its work
// queue, ENVOY_CATCHUP_REQUESTS, this way, each pull gated on a free reader of the pool its
// operator's replays share (WithSlots).

package bus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// Delivery is one message a consumption pulled, as the handler is handed it: the message as the
// stream stores it, and how many times the durable has delivered it, this delivery included.
type Delivery struct {
	Message SubjectMessage
	Count   uint64
}

// outcomeKind is what an Outcome has the consumption send for its message.
type outcomeKind uint8

const (
	// outcomeRetry is the zero kind, so an Outcome a handler leaves unset hands its message back
	// at once, as Retry(0) does, rather than acknowledge work the handler did not say it did.
	outcomeRetry outcomeKind = iota
	outcomeDone
	outcomePoison
)

// Outcome is what a handler answers for its delivery: Done, Retry or Poison. The zero Outcome is
// Retry(0).
type Outcome struct {
	kind   outcomeKind
	delay  time.Duration
	reason string
}

// Done is the outcome of a message the handler finished with: the consumption acknowledges it
// after the handler returns and waits for the server's confirmation of the acknowledgement.
func Done() Outcome { return Outcome{kind: outcomeDone} }

// Retry is the outcome of a message the durable is to deliver again after delay: the consumption
// naks it with that delay, and Retry(0), or a delay of 0 or less, naks it for redelivery at once.
func Retry(delay time.Duration) Outcome { return Outcome{kind: outcomeRetry, delay: delay} }

// Poison is the outcome of a message the durable is never to deliver again: the consumption
// terminates it with reason, which the server names in its advisory.
func Poison(reason string) Outcome { return Outcome{kind: outcomePoison, reason: reason} }

// ConsumeOption configures a consumption (Consume).
type ConsumeOption interface{ applyConsume(*consumeOpts) }

type consumeOption func(*consumeOpts)

func (o consumeOption) applyConsume(opts *consumeOpts) { o(opts) }

type consumeOpts struct {
	// slots is WithSlots' channel, nil for the consumption's own channel of one slot.
	slots chan struct{}
	// prunesAt is how many acknowledged sequences the consumption keeps before it drops those at
	// or below the durable's ack floor (Consumption.remember): ackedPruneAt outside the package's
	// tests.
	prunesAt int
	// outcomeSent, when not nil, runs once a nak or a termination is handed to its connection and
	// before the flush that confirms it (Consumption.sendFlushed). It is nil outside the package's
	// tests.
	outcomeSent func()
}

// WithSlots gates each pull of the consumption on slots: it pulls one message only after it sends
// a token into slots, and takes the token back once that message's outcome is sent or once a pull
// returns none. A caller that shares the channel with other work, as the catch-up service shares
// its pool of readers with its operator's replays, so has the consumption pull only while a token
// fits, and runs at most as many handlers at once as slots holds. Without it, the consumption runs
// one handler at a time.
func WithSlots(slots chan struct{}) ConsumeOption {
	return consumeOption(func(o *consumeOpts) { o.slots = slots })
}

// ackedPruneAt is how many acknowledged sequences a consumption keeps before it reads the durable's
// ack floor and drops every sequence at or below it (Consumption.remember): a sequence the durable
// acknowledged through its floor is never delivered again. It bounds the set by the messages still
// outstanding, so a consumption that runs for months holds no sequence of each one it acknowledged.
const ackedPruneAt = 1024

// pullRetryWait is how long a consumption waits after a pull that failed for any reason but its
// own expiry before it pulls again, so a durable that is gone or a server that refuses the pull
// costs a pull a second rather than a pull as fast as the server answers.
const pullRetryWait = time.Second

// Consumption is one durable pull a Consume started, which runs until Stop.
type Consumption struct {
	client          *Client
	stream, durable string
	handle          func(context.Context, Delivery) Outcome
	// slots is the channel each pull sends a token into first (WithSlots, or a channel of one slot
	// of the consumption's own, which runs one handler at a time).
	slots chan struct{}
	// run is the context of the pulls and of every handler, which Stop ends.
	run    context.Context
	cancel context.CancelFunc
	// pulled is closed when the pull loop has ended, and handlers counts the deliveries whose
	// handler or outcome is still running.
	pulled   chan struct{}
	handlers sync.WaitGroup

	mu sync.Mutex
	// consumer is the durable's handle on conn, the connection the consumption last bound it on
	// (bind), and ackWait the durable's acknowledgement wait it read then.
	consumer jetstream.Consumer
	conn     *nats.Conn
	ackWait  time.Duration
	// acked holds the stream sequences the consumption acknowledged (remember), until the durable's
	// ack floor passes them; prunesAt is how many it holds when it next reads that floor, and
	// pruneEvery how many more than it kept it lets in before the read after that.
	acked      map[uint64]struct{}
	prunesAt   int
	pruneEvery int
	// stopFailures holds the failures of the outcomes sent once Stop began, which Stop answers.
	stopFailures []error
	// outcomeSent is consumeOpts.outcomeSent.
	outcomeSent func()
}

// Consume binds the existing pull durable named durable of stream and pulls its messages one at a
// time, until Stop, handing each to handle as a Delivery and sending the Outcome handle answers.
// It never creates or changes a durable: its settings, what it retries and its delays are the
// caller's. ctx bounds the bind alone, a read of the durable (CONSUMER.INFO) that the durable's
// leader answers: a durable the stream does not hold is ErrNoConsumer, and a stream that does not
// exist ErrNoStream. One carrying no deadline is bounded by the client's request wait
// (jetStreamWait).
//
// Each pull waits for a token of the consumption's slots first (WithSlots; without it, the
// consumption runs one handler at a time), and asks the durable for one message. A pull that
// expires with none is made again at once; one that fails otherwise is made again after
// pullRetryWait. Each handler runs on a goroutine of its own, under a context that ends at Stop,
// carrying ctx's values. While a handler runs past a third of the durable's acknowledgement wait,
// the consumption tells the server the message is in progress, every third of that wait, so the
// durable does not deliver it again meanwhile. Once the handler returns, the consumption sends its
// outcome on a context of its own, bounded by the client's request wait, and then gives the token
// back: Done acknowledges the message and waits for the server's confirmation, Retry naks it with
// its delay (Retry(0) at once), Poison terminates it with its reason, and a nak or a termination is
// confirmed by a flush of the connection the message was delivered on. That flush confirms nothing
// once that connection has closed, or dropped since the nak or the termination was handed to it,
// and the outcome then fails. A delivery of a sequence this consumption already acknowledged, which
// the durable sends again only where that acknowledgement was lost, is acknowledged again with no
// handler call. A pull or an outcome that fails is logged with the client's logger: the durable
// delivers again whatever it was not told of.
//
// The consumption pulls on the client's connection, and binds the durable again on the connection
// the client dialled in place of a closed one. A message's outcome goes out on the connection the
// message came on.
func (c *Client) Consume(ctx context.Context, stream, durable string, handle func(context.Context, Delivery) Outcome, options ...ConsumeOption) (*Consumption, error) {
	opts := consumeOpts{prunesAt: ackedPruneAt}
	for _, option := range options {
		option.applyConsume(&opts)
	}
	if opts.slots == nil {
		opts.slots = make(chan struct{}, 1)
	}
	if err := checkName("stream", stream); err != nil {
		return nil, fmt.Errorf("bus: consume the durable %s of stream %s: %w", durable, stream, err)
	}
	if err := checkName("durable", durable); err != nil {
		return nil, fmt.Errorf("bus: consume the durable %s of stream %s: %w", durable, stream, err)
	}
	run, cancel := context.WithCancel(context.WithoutCancel(ctx))
	s := &Consumption{
		client:      c,
		stream:      stream,
		durable:     durable,
		handle:      handle,
		slots:       opts.slots,
		run:         run,
		cancel:      cancel,
		pulled:      make(chan struct{}),
		acked:       map[uint64]struct{}{},
		prunesAt:    opts.prunesAt,
		pruneEvery:  opts.prunesAt,
		outcomeSent: opts.outcomeSent,
	}
	bindCtx, cancelBind := c.requestBound(ctx)
	defer cancelBind()
	if _, _, err := s.bind(bindCtx); err != nil {
		cancel()
		return nil, err
	}
	go s.pull()
	return s, nil
}

// bind is the durable's handle on the client's connection now, and that connection, read again
// (CONSUMER.INFO) where the consumption holds none on that connection, with the durable's
// acknowledgement wait.
func (s *Consumption) bind(ctx context.Context) (jetstream.Consumer, *nats.Conn, error) {
	conn, err := s.client.liveConnection()
	if err != nil {
		return nil, nil, err
	}
	s.mu.Lock()
	consumer, bound := s.consumer, s.conn
	s.mu.Unlock()
	if consumer != nil && bound == conn {
		return consumer, conn, nil
	}
	js, err := jetstream.New(conn, jetstream.WithDefaultTimeout(s.client.jetStreamWait()))
	if err != nil {
		return nil, nil, err
	}
	consumer, err = js.Consumer(ctx, s.stream, s.durable)
	if err != nil {
		return nil, nil, fmt.Errorf("bus: bind the durable %s of stream %s: %w", s.durable, s.stream, jetStreamAnswer(err))
	}
	s.mu.Lock()
	s.consumer, s.conn, s.ackWait = consumer, conn, consumer.CachedInfo().Config.AckWait
	s.mu.Unlock()
	return consumer, conn, nil
}

// pull is the consumption's loop: a token of its slots, then one pull, until Stop.
func (s *Consumption) pull() {
	defer close(s.pulled)
	for {
		select {
		case s.slots <- struct{}{}:
		case <-s.run.Done():
			return
		}
		release := func() { <-s.slots }
		msg, conn, err := s.next()
		if err != nil {
			release()
			if s.run.Err() != nil {
				return
			}
			if errors.Is(err, nats.ErrTimeout) {
				// The pull expired with no message: the durable holds none for it now.
				continue
			}
			s.client.log().Warn("envoy nats pull failed; pulling again",
				slog.String("stream", s.stream), slog.String("durable", s.durable), slog.String("error", err.Error()))
			wait := time.NewTimer(pullRetryWait)
			select {
			case <-wait.C:
			case <-s.run.Done():
				wait.Stop()
				return
			}
			continue
		}
		s.handlers.Add(1)
		go func() {
			defer s.handlers.Done()
			defer release()
			s.deliver(msg, conn)
		}()
	}
}

// next is one pull of one message from the durable, which Stop ends, and the connection it came on.
func (s *Consumption) next() (jetstream.Msg, *nats.Conn, error) {
	consumer, conn, err := s.bind(s.run)
	if err != nil {
		return nil, nil, err
	}
	msg, err := consumer.Next(jetstream.FetchContext(s.run))
	if err != nil {
		return nil, nil, Reconnecting(err)
	}
	return msg, conn, nil
}

// deliver runs the handler on msg, which came on conn, and sends its outcome, or acknowledges msg
// again with no handler call where the consumption already acknowledged its sequence.
func (s *Consumption) deliver(msg jetstream.Msg, conn *nats.Conn) {
	meta, err := msg.Metadata()
	if err != nil {
		// Not a delivery of the durable's: a pull answers nothing else.
		s.client.log().Warn("envoy nats pull answered a message that is no delivery; dropping it",
			slog.String("stream", s.stream), slog.String("durable", s.durable), slog.String("error", err.Error()))
		return
	}
	if s.acknowledged(meta.Sequence.Stream) {
		s.send(msg, conn, meta.Sequence.Stream, Done())
		return
	}
	delivery := Delivery{
		Message: SubjectMessage{
			Subject:  msg.Subject(),
			Header:   msg.Headers(),
			Data:     msg.Data(),
			Sequence: meta.Sequence.Stream,
			Time:     meta.Timestamp,
		},
		Count: meta.NumDelivered,
	}
	stopProgress := s.keepInProgress(msg)
	outcome := s.handle(s.run, delivery)
	stopProgress()
	s.send(msg, conn, meta.Sequence.Stream, outcome)
}

// keepInProgress tells the server msg is in progress every third of the durable's acknowledgement
// wait, from a third of it on, until the function it returns is called, which returns once no
// in-progress is being sent.
func (s *Consumption) keepInProgress(msg jetstream.Msg) func() {
	s.mu.Lock()
	every := s.ackWait / 3
	s.mu.Unlock()
	if every <= 0 {
		return func() {}
	}
	done := make(chan struct{})
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				if err := msg.InProgress(); err != nil {
					s.client.log().Warn("envoy nats in-progress of a delivery failed",
						slog.String("stream", s.stream), slog.String("durable", s.durable), slog.String("error", err.Error()))
				}
			}
		}
	}()
	return func() {
		close(done)
		<-ended
	}
}

// send sends outcome for msg, the delivery of stream sequence seq that came on conn, on a context
// of its own bounded by the client's request wait, and logs a failure with the client's logger; a
// failure of an outcome sent once Stop began is kept for Stop to answer.
func (s *Consumption) send(msg jetstream.Msg, conn *nats.Conn, seq uint64, outcome Outcome) {
	ctx, cancel := s.client.requestBound(context.Background())
	defer cancel()
	stopping := s.run.Err() != nil
	var err error
	if outcome.kind == outcomeDone {
		err = s.acknowledge(ctx, msg)
		s.remember(seq)
	} else {
		err = s.sendFlushed(ctx, msg, conn, outcome)
	}
	if err == nil {
		return
	}
	err = fmt.Errorf("bus: send the outcome of the message at %d of the durable %s of stream %s: %w", seq, s.durable, s.stream, err)
	s.client.log().Warn("envoy nats outcome of a delivery failed; the durable delivers it again",
		slog.String("stream", s.stream), slog.String("durable", s.durable), slog.Uint64("sequence", seq), slog.String("error", err.Error()))
	if stopping {
		s.mu.Lock()
		s.stopFailures = append(s.stopFailures, err)
		s.mu.Unlock()
	}
}

// acknowledge acknowledges msg and waits within ctx for the server's confirmation. A publish the
// server refuses under the connection's grant is answered ErrPublishDenied as soon as the client
// records the refusal (refusedBy), rather than at the end of ctx.
func (s *Consumption) acknowledge(ctx context.Context, msg jetstream.Msg) error {
	_, err := refusedBy(clientOwning(s.client.Connection()), []string{msg.Reply()}, func() (struct{}, error) {
		return struct{}{}, msg.DoubleAck(ctx)
	})
	return Reconnecting(err)
}

// sendFlushed hands outcome, a nak or a termination of msg, to conn, the connection msg came on,
// and confirms it with a flush of conn within ctx. The outcome fails where that flush fails, as it
// does once conn has closed, and where nats.go reported conn dropped after the outcome was handed
// to it (lifeCurrent): a flush made after a drop confirms nothing written before it.
func (s *Consumption) sendFlushed(ctx context.Context, msg jetstream.Msg, conn *nats.Conn, outcome Outcome) error {
	life := followedLife(conn)
	var err error
	switch {
	case outcome.kind == outcomePoison:
		err = msg.TermWithReason(outcome.reason)
	case outcome.delay > 0:
		err = msg.NakWithDelay(outcome.delay)
	default:
		err = msg.Nak()
	}
	if err != nil {
		return Reconnecting(err)
	}
	if s.outcomeSent != nil {
		s.outcomeSent()
	}
	if err := conn.FlushWithContext(ctx); err != nil {
		return Reconnecting(err)
	}
	if !lifeCurrent(life) {
		return s.client.lostOrClosed(nil, false)
	}
	return nil
}

// acknowledged reports whether the consumption acknowledged stream sequence seq.
func (s *Consumption) acknowledged(seq uint64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.acked[seq]
	return ok
}

// remember records that the consumption acknowledged stream sequence seq. Once the set holds
// prunesAt sequences, it reads the durable's ack floor and drops every sequence at or below it,
// and next reads it once the set holds pruneEvery more than it kept; a read that fails drops
// nothing and is made again at the next acknowledgement.
func (s *Consumption) remember(seq uint64) {
	s.mu.Lock()
	s.acked[seq] = struct{}{}
	due := len(s.acked) >= s.prunesAt
	s.mu.Unlock()
	if !due {
		return
	}
	ctx, cancel := s.client.requestBound(context.Background())
	defer cancel()
	state, err := s.client.ConsumerState(ctx, s.stream, s.durable)
	if err != nil {
		s.client.log().Debug("envoy nats could not read a durable's ack floor; keeping its acknowledged sequences",
			slog.String("stream", s.stream), slog.String("durable", s.durable), slog.String("error", err.Error()))
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for acked := range s.acked {
		if acked <= state.AckFloor {
			delete(s.acked, acked)
		}
	}
	s.prunesAt = len(s.acked) + s.pruneEvery
}

// Stop ends the consumption: it ends the context of every pull and handler, stops pulling, waits
// for each running handler to return and for its outcome to be sent, and then returns. It answers
// the failures of the outcomes sent once it began, joined, or nil; the durable delivers each such
// message again. A second Stop waits as the first does and answers nil.
func (s *Consumption) Stop() error {
	s.cancel()
	<-s.pulled
	s.handlers.Wait()
	s.mu.Lock()
	defer s.mu.Unlock()
	failures := s.stopFailures
	s.stopFailures = nil
	return errors.Join(failures...)
}
