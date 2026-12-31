package bus

import (
	"context"
	"errors"
	"slices"

	"github.com/nats-io/nats.go/jetstream"
)

// ErrPlaceUnknown says that a session has no consumer and that no note names its place, where the caller
// allowed no create without one.
var ErrPlaceUnknown = errors.New("bus: the session has no consumer, and no note names its place")

// Unplaced is what a create does for a session that has no consumer and no place, neither in the session's
// note nor in this process.
type Unplaced int

const (
	// AtOwnStart starts it where a new session starts.
	AtOwnStart Unplaced = iota
	// AtOldestKept starts it at the oldest message that the stream holds, whatever start the caller asks.
	AtOldestKept
	// NotCreated creates none and answers ErrPlaceUnknown.
	NotCreated
)

// Standing reads the session's consumer as it stands and changes nothing. serves says whether its filter
// is the one of subjects. A relay may pull from it, and gets a message that awaits an acknowledgement
// again only once the consumer's ack wait has passed.
func (s *SessionConsumers) Standing(ctx context.Context, sessionID string, subjects []string) (start SessionConsumerStart, serves bool, err error) {
	info, err := s.Info(ctx, sessionID)
	if err != nil {
		return SessionConsumerStart{}, false, err
	}
	state, err := s.streamState(ctx)
	if err != nil {
		return SessionConsumerStart{}, false, err
	}
	filters, err := s.filtersOf(sessionID, subjects)
	if err != nil {
		return SessionConsumerStart{}, false, err
	}
	floor := ackFloor(info)
	start = SessionConsumerStart{
		Name: info.Name, CreatedAt: info.Created, StartSeq: floor + 1, Gap: floor+1 < state.firstSeq, StreamID: state.id,
		AckFloor: floor, FirstSeq: state.firstSeq, LastSeq: state.lastSeq, Redeliver: info.NumAckPending > 0,
	}.withPrior(info)
	return start, s.filtersOn(info.Config, filters), nil
}

func (s *SessionConsumers) filtersOf(sessionID string, subjects []string) ([]string, error) {
	if s.fresh != nil {
		return freshTarget(sessionID, subjects)
	}
	_, filters, err := sessionConsumerTarget(sessionID, subjects)
	return filters, err
}

func (s *SessionConsumers) filtersOn(config jetstream.ConsumerConfig, filters []string) bool {
	next, _ := s.updated(config, filters)
	return next.FilterSubject == config.FilterSubject && slices.Equal(next.FilterSubjects, config.FilterSubjects)
}

// NoteStart writes the start that only this process holds for the session's next consumer, kept or the one
// that a restart left, as the session's note, and forgets the one of the restart. noted is false where
// there is none. A consumer that is named anew at each create has its start in the record of its names.
func (s *SessionConsumers) NoteStart(ctx context.Context, sessionID string, kept uint64) (noted bool, err error) {
	name, valid := SessionConsumerName(sessionID)
	if s.fresh != nil || !valid {
		return false, nil
	}
	start := kept
	if pending, holds := s.pendingStart(name); holds && (start == 0 || pending < start) {
		start = pending
	}
	if start == 0 {
		return false, nil
	}
	if _, err := s.recordDeregisteredFloor(ctx, sessionID, start-1, s.isPendingPastEnd(name)); err != nil {
		return false, err
	}
	s.forgetStart(name)
	return true, nil
}

// HoldsStart reports whether this process holds a start that a restart left for the session's next consumer.
func (s *SessionConsumers) HoldsStart(sessionID string) bool {
	name, valid := SessionConsumerName(sessionID)
	if s.fresh != nil || !valid {
		return false
	}
	_, holds := s.pendingStart(name)
	return holds
}

// DeleteHandedOver deletes the consumer of a session whose place the record of its move holds. It writes
// no note of the place.
func (s *SessionConsumers) DeleteHandedOver(ctx context.Context, sessionID string) (deleted bool, err error) {
	if s.fresh != nil {
		answer, err := s.freshDelete(ctx, sessionID, nil)
		return answer.Deleted, err
	}
	name, valid := SessionConsumerName(sessionID)
	if !valid {
		return false, nil
	}
	if deleted, err = s.delete(ctx, name); err != nil {
		return deleted, err
	}
	s.forgetStart(name)
	return deleted, nil
}

func (s *SessionConsumers) forgetStart(name string) {
	s.setPendingStart(name, 0)
	s.forgetRestartRecord(name)
}
