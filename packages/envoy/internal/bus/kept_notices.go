package bus

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/topology"
)

// ErrKeptNoticesUnavailable wraps the error of a notice the kept-notices stream
// (topology.KeptNoticesStream) did not store because the hub holds no such stream. The notice is
// stored nowhere else: its writer keeps the copy or the stretch it would have ended, and writes the
// notice again once the topology Job has made the stream.
var ErrKeptNoticesUnavailable = errors.New("bus: the hub holds no " + topology.KeptNoticesStream + " stream to store the notice")

// KeptNoticeExpiredSubject is the subject of role's expiry notices on the kept-notices stream.
func KeptNoticeExpiredSubject(role string) string {
	return topology.KeptNoticesSubjectPrefix + "expired." + role
}

// KeptNoticeGivenUpSubject is the subject of role's given-up notices on the kept-notices stream.
func KeptNoticeGivenUpSubject(role string) string {
	return topology.KeptNoticesSubjectPrefix + "given-up." + role
}

func (c *Client) publishKeptNotice(ctx context.Context, subject string, data []byte, msgID string) error {
	header := nats.Header{nats.ExpectedStreamHdr: {topology.KeptNoticesStream}, nats.MsgIdHdr: {msgID}}
	_, err := c.publishStoredRaw(ctx, subject, data, header)
	if isNoStreamResponse(err) || errors.Is(err, nats.ErrNoResponders) || errors.Is(err, jetstream.ErrNoStreamResponse) {
		return fmt.Errorf("%w: %w", ErrKeptNoticesUnavailable, err)
	}
	return err
}

// keptNoticesPullWait bounds how long TakeKeptNotices waits for the answer to its pull.
const keptNoticesPullWait = 500 * time.Millisecond

// keptNoticesPullHold is the longest the server holds a take's pull for a first notice (pullOwn's
// hold). A no_wait pull that names an expiry is held until the expiry on a durable that holds
// nothing, so a short hold keeps an expiry pass from waiting out keptNoticesPullWait on an empty
// durable. It is not zero: a no_wait pull with no expiry is answered 404 at once, also when a notice
// whose publish the stream acknowledged has not yet reached the durable, since the stream signals
// its consumers after it answers the publish.
const keptNoticesPullHold = 50 * time.Millisecond

// ErrKeptNoticesUnanswered is the answer of TakeKeptNotices when nothing came back to its pull before
// it gave up waiting: no notice and no status (pullOwn). The server answers a pull of a durable it
// holds by the pull's hold, with 408 when the durable held no notice, and refuses a pull it cannot
// take at once; a pull with no answer at all ran on a connection that carries nothing back, as one
// that went silent.
var ErrKeptNoticesUnanswered = errors.New("bus: nothing answered the pull of Dispatch's " + topology.KeptNoticesDurable + " durable on " + topology.KeptNoticesStream)

// TakeKeptNotices pulls at most max notices from Dispatch's durable on the kept-notices stream
// (topology.KeptNoticesDurable) without waiting for more than the stream holds, so a take from a
// durable that holds no notice answers none when keptNoticesPullHold ends and holds up no expiry
// pass: each one stays the durable's until it is acknowledged (CIMessage.Ack), and comes again
// after the durable's AckWait when it is not. A missing durable or stream returns
// nats.ErrNoResponders. A pull while the
// client has no connection returns ErrReconnecting, as every other read of the expiry pass does. A
// pull nothing answers returns ErrKeptNoticesUnanswered, not an empty take: the expiry pass fails on
// it, so its watcher probes the connection and a silent holder gives the publisher hold up
// (outbox passKeptExpiriesWhileNATSAnswers), as on a read that times out.
func (c *Client) TakeKeptNotices(ctx context.Context, max int) ([]CIMessage, error) {
	taken, answered, err := c.fetchCIFrom(ctx, topology.KeptNoticesStream, topology.KeptNoticesDurable, max, keptNoticesPullWait, keptNoticesPullHold)
	switch {
	case errors.Is(err, errCINotConnected):
		return taken, fmt.Errorf("%w: %w", ErrReconnecting, err)
	case err == nil && !answered:
		return taken, ErrKeptNoticesUnanswered
	}
	return taken, err
}

// ErrKeptNoticesDurableUncreatable is the answer of EnsureKeptNoticesDurable when Dispatch's durable
// is missing and nothing answers its create on this connection: under the containment layout the
// kept-notices stream is in STORE, which takes no consumer create from CLIENTS, so the topology Job
// (topology.KeptNoticesDurableConfig) makes the durable there and Dispatch cannot.
var ErrKeptNoticesDurableUncreatable = errors.New("bus: Dispatch's " + topology.KeptNoticesDurable + " durable is missing on " + topology.KeptNoticesStream + " and this connection cannot create it; the topology Job makes it")

// EnsureKeptNoticesDurable creates Dispatch's durable from its declared row
// (topology.KeptNoticesDurableConfig) when the kept-notices stream lacks it, as after the topology
// Job recreated a lost stream without it; the new durable starts at the stream's first message. It
// changes no durable the stream holds, answers ErrKeptNoticesUnavailable when the hub holds no
// stream, and ErrKeptNoticesDurableUncreatable when nothing answers the create, as under the
// containment layout.
func (c *Client) EnsureKeptNoticesDurable(ctx context.Context) error {
	state, err := c.CIConsumerInfoOn(ctx, topology.KeptNoticesStream, topology.KeptNoticesDurable)
	switch {
	case err != nil:
		return err
	case state.StreamAbsent:
		return ErrKeptNoticesUnavailable
	case state.Exists:
		return nil
	}
	err = c.createDurableOn(ctx, topology.KeptNoticesStream, topology.KeptNoticesDurableConfig(), ErrKeptNoticesUnavailable)
	switch {
	case errors.Is(err, ErrDurableExists):
		return nil
	case errors.Is(err, nats.ErrNoResponders):
		return fmt.Errorf("%w: %w", ErrKeptNoticesDurableUncreatable, err)
	}
	return err
}

// DispatchKeptExpiredDurable is Dispatch's durable on the notification stream (Stream) that holds
// the expiry notices stored on the notification subjects (KeptExpiredSubject). The role service
// writes its notices there alone, with a final reason (internal/roleservice); the listeners write
// each of theirs there as well as on the kept-notices stream (Client.PublishKeptCopyExpiry), where
// Dispatch reads them through topology.KeptNoticesDurable. Dispatch creates this durable itself
// (EnsureKeptExpiredDurable): no topology row declares it.
const DispatchKeptExpiredDurable = "dispatch-kept-expired"

// DispatchKeptExpiredDurableConfig is the durable Dispatch creates on Stream. It delivers every
// stored notice, the stream's whole age on its first take, since Dispatch records a notice it
// recorded before as a repeat.
func DispatchKeptExpiredDurableConfig() nats.ConsumerConfig {
	return nats.ConsumerConfig{
		Durable:       DispatchKeptExpiredDurable,
		FilterSubject: KeptExpiredSubject(">"),
		AckPolicy:     nats.AckExplicitPolicy,
		DeliverPolicy: nats.DeliverAllPolicy,
		ReplayPolicy:  nats.ReplayInstantPolicy,
		MaxDeliver:    -1,
		MaxAckPending: 1000,
		AckWait:       2 * time.Minute,
	}
}

// ErrKeptExpiredUnanswered is the answer of TakeKeptExpired when nothing came back to its pull
// before it gave up waiting, as ErrKeptNoticesUnanswered is TakeKeptNotices's.
var ErrKeptExpiredUnanswered = errors.New("bus: nothing answered the pull of Dispatch's " + DispatchKeptExpiredDurable + " durable on " + Stream)

// TakeKeptExpired pulls at most max expiry notices from Dispatch's durable on the notification
// stream (DispatchKeptExpiredDurable), as TakeKeptNotices pulls the kept-notices stream's: each one
// stays the durable's until it is acknowledged, a missing durable returns nats.ErrNoResponders, a
// pull with no connection ErrReconnecting and a pull nothing answers ErrKeptExpiredUnanswered.
func (c *Client) TakeKeptExpired(ctx context.Context, max int) ([]CIMessage, error) {
	taken, answered, err := c.fetchCIFrom(ctx, Stream, DispatchKeptExpiredDurable, max, keptNoticesPullWait, keptNoticesPullHold)
	switch {
	case errors.Is(err, errCINotConnected):
		return taken, fmt.Errorf("%w: %w", ErrReconnecting, err)
	case err == nil && !answered:
		return taken, ErrKeptExpiredUnanswered
	}
	return taken, err
}

// ErrKeptExpiredDurableUncreatable is the answer of EnsureKeptExpiredDurable when Dispatch's durable
// is missing and nothing answers its create on this connection.
var ErrKeptExpiredDurableUncreatable = errors.New("bus: Dispatch's " + DispatchKeptExpiredDurable + " durable is missing on " + Stream + " and this connection cannot create it")

// EnsureKeptExpiredDurable creates Dispatch's durable on the notification stream
// (DispatchKeptExpiredDurableConfig) when the stream lacks it. It changes no durable the stream
// holds, answers ErrStreamAbsent when the hub holds no such stream, and
// ErrKeptExpiredDurableUncreatable when nothing answers the create.
func (c *Client) EnsureKeptExpiredDurable(ctx context.Context) error {
	state, err := c.CIConsumerInfoOn(ctx, Stream, DispatchKeptExpiredDurable)
	switch {
	case err != nil:
		return err
	case state.StreamAbsent:
		return ErrStreamAbsent
	case state.Exists:
		return nil
	}
	err = c.createDurableOn(ctx, Stream, DispatchKeptExpiredDurableConfig(), ErrStreamAbsent)
	switch {
	case errors.Is(err, ErrDurableExists):
		return nil
	case errors.Is(err, nats.ErrNoResponders):
		return fmt.Errorf("%w: %w", ErrKeptExpiredDurableUncreatable, err)
	}
	return err
}
