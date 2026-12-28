package bus

import (
	"context"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// SessionPosition is where a session's consumer stood at At, on the clock of the server that leads it: the sequence it
// began at, its last delivery and its floor, both by the stream's sequence and by the consumer's own number.
type SessionPosition struct {
	Start         uint64
	Stream        uint64
	Consumer      uint64
	Floor         uint64
	FloorConsumer uint64
	At            time.Time
}

func sessionPositionOf(info *jetstream.ConsumerInfo) SessionPosition {
	floorConsumer := info.AckFloor.Consumer
	if info.NumAckPending == 0 {
		floorConsumer = info.Delivered.Consumer
	}
	return SessionPosition{
		Start: info.Config.OptStartSeq, Stream: info.Delivered.Stream, Consumer: info.Delivered.Consumer,
		Floor: ackFloor(info), FloorConsumer: floorConsumer, At: info.TimeStamp,
	}
}

// Position reads where sessionID's consumer stands. It says nothing of mail that has left the stream: the consumer's
// floor passes a message that expired unread.
func (s *SessionConsumers) Position(ctx context.Context, sessionID string) (SessionPosition, error) {
	info, err := s.Info(ctx, sessionID)
	if err != nil {
		return SessionPosition{}, err
	}
	return sessionPositionOf(info), nil
}
