package bus

import (
	"context"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// SessionPosition is one answer of the server that leads a session's consumer: where the consumer that was made at
// Created, on the stream StreamID, stood at At, on that server's clock. Start is the sequence it began at. Its last
// delivery and its floor stand by the stream's sequence and by the consumer's own number, which begins at 1 again for a
// consumer that is made again. The stream sequence of the last delivery also moves past mail that is not the
// session's, on a consumer with several copies.
type SessionPosition struct {
	StreamID      string
	Created       time.Time
	Start         uint64
	Stream        uint64
	Consumer      uint64
	Floor         uint64
	FloorConsumer uint64
	At            time.Time
}

// SessionLook is what an idle heartbeat says of a consumer: after its delivery with the number Consumer it has looked
// through the stream as far as Stream for the next one. It passes a message that left the stream unread without a word,
// and it carries no time.
type SessionLook struct {
	Stream   uint64
	Consumer uint64
}

func sessionLookOf(header nats.Header) (look SessionLook, told bool) {
	stream, streamErr := strconv.ParseUint(header.Get("Nats-Last-Stream"), 10, 64)
	consumer, consumerErr := strconv.ParseUint(header.Get("Nats-Last-Consumer"), 10, 64)
	return SessionLook{Stream: stream, Consumer: consumer}, streamErr == nil && consumerErr == nil
}

// After is p with a look of the same consumer that was noted before the question for p. A consumer with one copy
// reports its last delivery as p.Stream, however far it has looked. A look from before or after another delivery says
// nothing here: that delivery may still be on its way.
func (p SessionPosition) After(look SessionLook) SessionPosition {
	if look.Consumer == p.Consumer {
		p.Stream = max(p.Stream, look.Stream)
	}
	return p
}

func sessionPositionOf(streamID string, info *jetstream.ConsumerInfo) SessionPosition {
	floorConsumer := info.AckFloor.Consumer
	if info.NumAckPending == 0 {
		floorConsumer = info.Delivered.Consumer
	}
	return SessionPosition{
		StreamID: streamID, Created: info.Created, Start: info.Config.OptStartSeq,
		Stream: info.Delivered.Stream, Consumer: info.Delivered.Consumer,
		Floor: ackFloor(info), FloorConsumer: floorConsumer, At: info.TimeStamp,
	}
}

// Position reads where sessionID's consumer stands on the stream at streamID. It says nothing of mail that has left the
// stream: the consumer's floor passes a message that expired unread.
func (s *SessionConsumers) Position(ctx context.Context, streamID, sessionID string) (SessionPosition, error) {
	info, err := s.Info(ctx, sessionID)
	if err != nil {
		return SessionPosition{}, err
	}
	return sessionPositionOf(streamID, info), nil
}

// ExpiryPosition is the position that a relay begins at. A consumer that the start made has delivered nothing, and the
// floor of the one before it speaks for the mail before the new one's start.
func (start SessionConsumerStart) ExpiryPosition() SessionPosition {
	position := start.Position
	if position.At.IsZero() {
		position = SessionPosition{Start: start.StartSeq, Floor: start.AckFloor}
	}
	if start.Created {
		position.Stream, position.Consumer, position.FloorConsumer = 0, 0, 0
	}
	position.StreamID, position.Created = start.StreamID, start.CreatedAt
	return position
}
