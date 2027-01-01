package envoybus

import (
	"context"
	"errors"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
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

// StoredAck names the stored copy. Duplicate says that the stream held it before this publish, and
// Resent that this publish went out twice, so that its own first try can be that copy.
type StoredAck struct {
	Sequence  uint64
	Duplicate bool
	Resent    bool
}

// DirectSendAttempt names one delivery attempt. Attempts of one message can share a publication id.
type DirectSendAttempt struct {
	Session string
	Message string
	Attempt int
}

// DirectSendPublication is what a listener's resolve answers for a direct Send, with the event's id.
type DirectSendPublication struct {
	StreamID string
	EventID  string
	Epoch    string
}

func (p *Publisher) Close() { p.client.Close() }

// PublishStoredAck stores one copy of item on subject under publicationID, whatever topic item names,
// so the stream stores a message once that goes out under the same id on another subject too. It
// refuses with ErrTooLarge a copy that the listener's send route would refuse: one of Dispatch's, or one
// marked with a role, that leaves less than native.OriginHeaderRoomBytes free.
func (p *Publisher) PublishStoredAck(ctx context.Context, subject string, item listenerwire.Envelope, publicationID string) (StoredAck, error) {
	if publicationID == "" {
		return StoredAck{}, ErrNoPublicationID
	}
	if err := p.awaitPayloadLimit(ctx); err != nil {
		return StoredAck{}, err
	}
	if err := p.client.FirstCopyTooLarge(item, publicationID, bus.Keep{}); err != nil {
		return StoredAck{}, err
	}
	ack, err := p.client.PublishStoredAck(ctx, subject, item, publicationID)
	return StoredAck{Sequence: ack.Sequence, Duplicate: ack.Duplicate, Resent: ack.Resent}, err
}

// PublishDirectSend is PublishStoredAck for a person's direct Send whose receiver, epoch, records its
// first handling. The headers that name the attempt count against the same room.
func (p *Publisher) PublishDirectSend(ctx context.Context, subject string, item listenerwire.Envelope, publicationID string, send listenerwire.DirectSend, epoch string) (StoredAck, error) {
	if publicationID == "" {
		return StoredAck{}, ErrNoPublicationID
	}
	if err := p.awaitPayloadLimit(ctx); err != nil {
		return StoredAck{}, err
	}
	ack, err := p.client.PublishEnrolledDirectSend(ctx, subject, item, publicationID, send, epoch)
	return StoredAck{Sequence: ack.Sequence, Duplicate: ack.Duplicate, Resent: ack.Resent}, err
}

// awaitPayloadLimit waits for the connection, as the publish would: before the first one the server's
// max payload is unknown, and a copy of any size passes the check of its size.
func (p *Publisher) awaitPayloadLimit(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, bus.PublishBound)
	defer cancel()
	_, _, err := bus.BoundedOnConnection(ctx, p.client, func() (struct{}, error) { return struct{}{}, nil })
	return err
}

// RecordDirectSendOrigin writes where the stream stored a direct Send, for the listener that proves its
// first handling. It is a step of its own after the publish, so a caller that stops between the two
// leaves a stored Send without a record. It writes nothing for a duplicate, which names a copy that an
// earlier attempt stored or, with Resent, the first try of this publish: the acknowledgement does not
// say which.
func (p *Publisher) RecordDirectSendOrigin(ctx context.Context, attempt DirectSendAttempt, publication DirectSendPublication, ack StoredAck) error {
	if ack.Duplicate {
		return nil
	}
	return p.client.RecordDirectSendOrigin(ctx,
		bus.DirectSendAttempt{Session: attempt.Session, Message: attempt.Message, Attempt: attempt.Attempt},
		bus.DirectSendPublication{StreamID: publication.StreamID, Sequence: ack.Sequence, EventID: publication.EventID, Epoch: publication.Epoch})
}
