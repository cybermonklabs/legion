package envoybus

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
)

var (
	ErrNoPublicationID    error = errors.New("a stored publication requires a publication id")
	ErrWindowDeadline     error = bus.ErrWindowDeadline
	ErrUnavailable        error = bus.ErrUnavailable
	ErrNotAcknowledged    error = bus.ErrNotAcknowledged
	ErrPublishUnconfirmed error = bus.ErrPublishUnconfirmed
	ErrPublishDenied      error = bus.ErrPublishDenied
	ErrPublicationRefused error = bus.ErrRefused
	ErrNotCaptured        error = bus.ErrNotCaptured
	ErrStreamFull         error = bus.ErrStreamFull
	ErrUnacknowledged     error = bus.ErrUnacknowledged
)

const (
	DispatchTopicPrefix string                    = bus.DispatchTopicPrefix
	SessionGone         listenerwire.SessionState = session.Gone
)

// PublishWindow sends one batch on one connection and observes its moving deadline.
type PublishWindow struct {
	sender bus.Sender
}

// ForwardOptions retains a session forward's publication identity and acknowledgement wait.
type ForwardOptions struct {
	MsgID   string
	Timeout time.Duration
}

// StoredAck identifies the stored copy and whether an earlier publication already stored it.
type StoredAck struct {
	Sequence  uint64
	Duplicate bool
	Resent    bool
}

// WindowUntil opens a send window on this publisher's existing connection.
func (p *Publisher) WindowUntil(deadline func() time.Time) *PublishWindow {
	return &PublishWindow{sender: p.client.WindowUntil(deadline)}
}

// FirstStoredSequence reads the sequence of the first message the notification stream holds.
func (p *Publisher) FirstStoredSequence(ctx context.Context) (uint64, error) {
	first, err := p.client.NextStoredMessage(ctx, ">", 1)
	return first.Sequence, err
}

// Connected returns the last connection event's connected flag.
func (p *Publisher) Connected() bool { return p.client.Connected() }

// ConnectionChanged returns a channel closed by the next connection event.
func (p *Publisher) ConnectionChanged() <-chan struct{} { return p.client.ConnectionChanged() }

// Close closes this publisher's connection.
func (p *Publisher) Close() { p.client.Close() }

func publicationError(err error) <-chan error {
	answer := make(chan error, 1)
	answer <- err
	return answer
}

// PublishAsync stores item under its envelope-derived publication id and refuses an empty id.
func (w *PublishWindow) PublishAsync(item listenerwire.Envelope) <-chan error {
	return w.PublishStoredAsync(item.Topic, item, bus.StoredMsgID(item))
}

// PublishStoredAsync stores item on subject under publicationID and refuses an empty id before sending.
func (w *PublishWindow) PublishStoredAsync(subject string, item listenerwire.Envelope, publicationID string) <-chan error {
	if publicationID == "" {
		return publicationError(ErrNoPublicationID)
	}
	return w.sender.PublishStoredAsync(subject, item, publicationID)
}

// ForwardToSession stores the forward on the session's existing address and waits only for its storage acknowledgement.
func (w *PublishWindow) ForwardToSession(session string, item listenerwire.Envelope, options ForwardOptions) <-chan error {
	if options.MsgID == "" {
		return publicationError(ErrNoPublicationID)
	}
	return w.sender.Request(contracts.LegacyAgentSubject(session), item, bus.RequestOptions{MsgID: options.MsgID, Timeout: options.Timeout})
}

// Probe checks that the window's pinned connection still answers within timeout.
func (w *PublishWindow) Probe(timeout time.Duration) error { return w.sender.Probe(timeout) }

// PublishStoredAck stores one copy under publicationID and refuses an empty id before sending.
func (p *Publisher) PublishStoredAck(ctx context.Context, subject string, item listenerwire.Envelope, publicationID string) (StoredAck, error) {
	if publicationID == "" {
		return StoredAck{}, ErrNoPublicationID
	}
	ack, err := p.client.PublishStoredAck(ctx, subject, item, publicationID)
	return StoredAck{Sequence: ack.Sequence, Duplicate: ack.Duplicate, Resent: ack.Resent}, err
}

// PublishAckWithin stores item under its envelope-derived publication id within ctx.
func (p *Publisher) PublishAckWithin(ctx context.Context, item listenerwire.Envelope) (StoredAck, error) {
	return p.PublishStoredAck(ctx, item.Topic, item, bus.StoredMsgID(item))
}

// PublishReportingDuplicateWithin stores item and reports an existing copy within ctx.
func (p *Publisher) PublishReportingDuplicateWithin(ctx context.Context, item listenerwire.Envelope) (bool, error) {
	ack, err := p.PublishAckWithin(ctx, item)
	return ack.Duplicate, err
}

// PublishWithin stores item within ctx and refuses an empty publication id.
func (p *Publisher) PublishWithin(ctx context.Context, item listenerwire.Envelope) error {
	_, err := p.PublishAckWithin(ctx, item)
	return err
}

// AwaitPublication runs one publication and waits for it until ctx ends. answered is false when
// ctx ended first, and the publication can then still store its copy.
func AwaitPublication(ctx context.Context, publish func() (duplicate bool, err error)) (duplicate, answered bool, err error) {
	return bus.Bounded(ctx, nil, publish)
}

// Publish stores item within the transport's ordinary publication bound.
func (p *Publisher) Publish(item listenerwire.Envelope) error {
	if bus.StoredMsgID(item) == "" {
		return ErrNoPublicationID
	}
	return p.client.Publish(item)
}

// PublishReportingDuplicate stores item and reports an existing copy within the ordinary publication bound.
func (p *Publisher) PublishReportingDuplicate(item listenerwire.Envelope) (bool, error) {
	if bus.StoredMsgID(item) == "" {
		return false, ErrNoPublicationID
	}
	return p.client.PublishReportingDuplicate(item)
}

// EnvelopeMsgIDOn returns item's stored identity using topic as its identity address.
func EnvelopeMsgIDOn(item listenerwire.Envelope, topic string) string {
	return bus.EnvelopeMsgIDOn(item, topic)
}

// StoredMsgID returns the envelope's existing stored identity.
func StoredMsgID(item listenerwire.Envelope) string { return bus.StoredMsgID(item) }

// ForwardMsgID returns the existing identity of key's copy on subject.
func ForwardMsgID(key, subject string) string { return bus.ForwardMsgID(key, subject) }

// StreamCaptures reports whether the notification stream contract includes topic.
func StreamCaptures(topic string) bool { return bus.StreamCaptures(topic) }
