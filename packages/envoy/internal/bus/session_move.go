package bus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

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
// covers subjects. start.Unsettled says that the stream may have lost messages that the consumer was past.
// A relay may pull from the consumer, and gets a message that awaits an acknowledgement again only once
// its ack wait has passed.
func (s *SessionConsumers) Standing(ctx context.Context, sessionID string, subjects []string) (start SessionConsumerStart, serves bool, err error) {
	filters, err := s.filtersOf(sessionID, subjects)
	if err != nil {
		return SessionConsumerStart{}, false, err
	}
	info, err := s.standingInfo(ctx, sessionID)
	if err != nil {
		return SessionConsumerStart{}, false, err
	}
	state, err := s.streamState(ctx)
	if err != nil {
		return SessionConsumerStart{}, false, err
	}
	floor := ackFloor(info)
	start = SessionConsumerStart{
		Name: info.Name, CreatedAt: info.Created, StartSeq: floor + 1, Gap: floor+1 < state.firstSeq, StreamID: state.id,
		AckFloor: floor, FirstSeq: state.firstSeq, LastSeq: state.lastSeq, Redeliver: info.NumAckPending > 0,
		HandedOut: handedOutBefore(info),
	}.withPrior(info)
	s.doubtEnd(ctx, sessionID, start, state)
	start.Unsettled = s.unsettledEnd(sessionID)
	return start, covers(info.Config, filters), nil
}

// standingInfo leaves an open replacement open. The consumer can have passed mail of a topic that it lacked,
// and only the replacement holds the start before that mail. It does not show whether it ever lacked one:
// another process can have written the topic to it since.
func (s *SessionConsumers) standingInfo(ctx context.Context, sessionID string) (*jetstream.ConsumerInfo, error) {
	if s.fresh == nil {
		return s.Info(ctx, sessionID)
	}
	sel, err := s.freshSelected(ctx, sessionID, s.fresh.names.SelectStanding)
	if err != nil && sel.Unsettled {
		err = fmt.Errorf("%w: session %s", ErrSessionConsumerUnsettled, sessionID)
	}
	return sel.Info, err
}

func (s *SessionConsumers) filtersOf(sessionID string, subjects []string) ([]string, error) {
	if s.fresh != nil {
		return freshTarget(sessionID, subjects)
	}
	_, filters, err := sessionConsumerTarget(sessionID, subjects)
	return filters, err
}

func covers(config jetstream.ConsumerConfig, filters []string) bool {
	var stands [][]string
	for _, filter := range append(slices.Clone(config.FilterSubjects), config.FilterSubject) {
		stands = append(stands, strings.Split(filter, "."))
	}
	return !slices.ContainsFunc(filters, func(filter string) bool {
		return !subjectCoveredByFilters(strings.Split(filter, "."), stands)
	})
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
	if _, err := s.recordDeregisteredFloor(ctx, sessionID, start-1, s.handedOutFor(sessionID, name), time.Time{}, s.isPendingPastEnd(name)); err != nil {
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

// DeleteHandedOver deletes the consumer of a session whose place the record of its move holds. With a
// fixed name it writes no note of the place. A consumer that is named anew at each create leaves the
// note that every delete of it leaves, so its delete is refused with ErrOldStreamEnd while NATS names
// an end of the stream before the session's position.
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
	s.forgetEnd(endOf{sessionID: sessionID})
	return deleted, nil
}

// forgetStart also takes the start from a create that can still be made: once that create is lost, its
// start would be the pending one again, and the session would come back to mail that it has handled.
func (s *SessionConsumers) forgetStart(name string) {
	s.pendingMu.Lock()
	s.setPendingStartLocked(name, 0)
	if sent, underWay := s.creating[name]; underWay {
		sent.start.StartSeq, sent.start.Clamped = 0, false
		s.creating[name] = sent
	}
	s.pendingMu.Unlock()
	s.forgetRestartRecord(name)
}
