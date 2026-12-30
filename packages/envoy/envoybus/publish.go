package envoybus

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
)

var (
	ErrNoPublicationID    error = errors.New("a stored publication requires a publication id")
	ErrWindowDeadline     error = bus.ErrWindowDeadline
	ErrNotAcknowledged    error = bus.ErrNotAcknowledged
	ErrPublishUnconfirmed error = bus.ErrPublishUnconfirmed
	ErrPublishDenied      error = bus.ErrPublishDenied
	ErrPublicationRefused error = bus.ErrRefused
	ErrNotCaptured        error = bus.ErrNotCaptured
	ErrStreamFull         error = bus.ErrStreamFull
	ErrUnacknowledged     error = bus.ErrUnacknowledged
)

// StoredAck identifies the stored copy and whether an earlier publication already stored it.
type StoredAck struct {
	Sequence  uint64
	Duplicate bool
	Resent    bool
}

// DirectSendAttempt names an attempted delivery, independently of its publication's deduplication id.
type DirectSendAttempt struct {
	Session string
	Message string
	Attempt int
}

// DirectSendPublication identifies an enrolled event and its registered receiver.
type DirectSendPublication struct {
	StreamID string
	EventID  string
	Epoch    string
}

// Close closes this publisher's connection.
func (p *Publisher) Close() { p.client.Close() }

// PublishStoredAck stores one copy under publicationID and refuses an empty id before sending.
func (p *Publisher) PublishStoredAck(ctx context.Context, subject string, item listenerwire.Envelope, publicationID string) (StoredAck, error) {
	if publicationID == "" {
		return StoredAck{}, ErrNoPublicationID
	}
	ack, err := p.client.PublishStoredAck(ctx, subject, item, publicationID)
	return StoredAck{Sequence: ack.Sequence, Duplicate: ack.Duplicate, Resent: ack.Resent}, err
}

// PublishDirectSend stores an enrolled direct Send under its caller's subject and publication id.
func (p *Publisher) PublishDirectSend(ctx context.Context, subject string, item listenerwire.Envelope, publicationID string, send listenerwire.DirectSend, epoch string) (StoredAck, error) {
	if publicationID == "" {
		return StoredAck{}, ErrNoPublicationID
	}
	ack, err := p.client.PublishEnrolledDirectSend(ctx, subject, item, publicationID, send, epoch)
	return StoredAck{Sequence: ack.Sequence, Duplicate: ack.Duplicate, Resent: ack.Resent}, err
}

// RecordDirectSendOrigin records only a nonduplicate acknowledgement, using its stored sequence.
func (p *Publisher) RecordDirectSendOrigin(ctx context.Context, attempt DirectSendAttempt, publication DirectSendPublication, ack StoredAck) error {
	if ack.Duplicate {
		return nil
	}
	return p.client.RecordDirectSendOrigin(ctx,
		bus.DirectSendAttempt{Session: attempt.Session, Message: attempt.Message, Attempt: attempt.Attempt},
		bus.DirectSendPublication{StreamID: publication.StreamID, Sequence: ack.Sequence, EventID: publication.EventID, Epoch: publication.Epoch})
}
