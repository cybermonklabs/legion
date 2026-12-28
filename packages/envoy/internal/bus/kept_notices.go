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

const keptNoticesPullWait = 500 * time.Millisecond

// TakeKeptNotices pulls at most max notices from Dispatch's durable on the kept-notices stream
// (topology.KeptNoticesDurable) without waiting for more than the stream holds: each one stays the
// durable's until it is acknowledged (CIMessage.Ack), and comes again after the durable's AckWait
// when it is not. A durable or stream the hub lacks answers ErrCIPullRefused: the server has no
// responder for the pull of a durable it does not hold. A pull while the client has no connection
// answers ErrReconnecting, as every other read of the expiry pass does.
func (c *Client) TakeKeptNotices(ctx context.Context, max int) ([]CIMessage, error) {
	taken, err := c.FetchCIFrom(ctx, topology.KeptNoticesStream, topology.KeptNoticesDurable, max, keptNoticesPullWait)
	switch {
	case errors.Is(err, nats.ErrNoResponders):
		return taken, fmt.Errorf("%w: %w", ErrCIPullRefused, err)
	case errors.Is(err, errCINotConnected):
		return taken, fmt.Errorf("%w: %w", ErrReconnecting, err)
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
