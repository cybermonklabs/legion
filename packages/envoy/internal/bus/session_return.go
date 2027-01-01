package bus

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strconv"

	"github.com/nats-io/nats.go/jetstream"
)

// SessionReturn is where the record of a session's moves says that this path begins to serve a session that has
// come back to it: the number of the stay, and the last number of the log Log that is not for it any more. The
// zero SessionReturn is a session that never came back.
type SessionReturn struct {
	Stay, Start uint64
	Log         string
}

// stayMetadataKey is where the create of a consumer keeps the number of the stay that it serves.
const stayMetadataKey = "envoy.stay"

// SetReturns gives each session's return. Where a session has one, only a consumer and a note with the number of
// its stay count: any other is of a time before the other path served the session. returned must answer from
// memory.
func (s *SessionConsumers) SetReturns(returned func(sessionID string) SessionReturn) {
	s.returned = returned
}

func (s *SessionConsumers) returnOf(sessionID string) SessionReturn {
	if s.returned == nil {
		return SessionReturn{}
	}
	return s.returned(sessionID)
}

// record stands in for the note that a session which has come back does not have yet.
func (r SessionReturn) record(streamID string) (SessionResumeRecord, bool) {
	if r.Stay == 0 || r.Log != streamID {
		return SessionResumeRecord{}, false
	}
	return SessionResumeRecord{Floor: r.Start, StreamID: streamID, Stay: r.Stay, ofReturn: true}, true
}

func (r SessionReturn) isOf(stay uint64) bool { return r.Stay == 0 || r.Stay == stay }

func stayOf(info *jetstream.ConsumerInfo) uint64 { return stayIn(info.Config.Metadata) }

func stayIn(metadata map[string]string) uint64 {
	stay, _ := strconv.ParseUint(metadata[stayMetadataKey], 10, 64)
	return stay
}

func withStay(metadata map[string]string, stay uint64) map[string]string {
	if stay == 0 {
		return metadata
	}
	metadata = maps.Clone(metadata)
	if metadata == nil {
		metadata = map[string]string{}
	}
	metadata[stayMetadataKey] = strconv.FormatUint(stay, 10)
	return metadata
}

func (s *SessionConsumers) stayHeld(sessionID string) uint64 {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	return s.stays[sessionID]
}

// beginStay forgets what this process holds for the session's next consumer from before its return.
func (s *SessionConsumers) beginStay(sessionID string) SessionReturn {
	back := s.returnOf(sessionID)
	if back.Stay == 0 || s.stayHeld(sessionID) == back.Stay {
		return back
	}
	if name, valid := SessionConsumerName(sessionID); valid {
		s.forgetStart(name)
	}
	s.forgetEnd(endOf{sessionID: sessionID})
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	if s.stays == nil {
		s.stays = map[string]uint64{}
	}
	s.stays[sessionID] = back.Stay
	return back
}

func (s *SessionConsumers) infoOfStay(ctx context.Context, sessionID, name string, back SessionReturn) (*jetstream.ConsumerInfo, error) {
	info, err := s.info(ctx, name)
	if err != nil || back.isOf(stayOf(info)) {
		return info, err
	}
	if err := s.dropOfAnotherStay(ctx, sessionID); err != nil {
		return nil, err
	}
	return nil, notOfThisStay(sessionID)
}

func (s *SessionConsumers) dropOfAnotherStay(ctx context.Context, sessionID string) error {
	s.pendingMu.Lock()
	delete(s.stays, sessionID)
	s.pendingMu.Unlock()
	_, err := s.DeleteHandedOver(ctx, sessionID)
	s.beginStay(sessionID)
	return err
}

func notOfThisStay(sessionID string) error {
	return fmt.Errorf("%w: what stands for %s is from before its return", ErrSessionConsumerNotFound, sessionID)
}

func (s *SessionConsumers) beginFreshStay(ctx context.Context, sessionID string) error {
	back := s.beginStay(sessionID)
	if back.Stay == 0 {
		return nil
	}
	sel, err := s.freshCurrent(ctx, sessionID)
	switch {
	case errors.Is(err, ErrSessionConsumerNotFound) && !errors.Is(err, ErrSessionConsumerUnsettled):
		return nil
	case err != nil || back.isOf(stayOf(sel.Info)):
		return err
	}
	return s.dropOfAnotherStay(ctx, sessionID)
}

// placeWithout is the rule for a session that has come back and whose place is in another log: only an answer
// that can tell the session of the gap may make a consumer.
func (r SessionReturn) placeWithout(asked, other Unplaced) Unplaced {
	if r.Stay != 0 && asked == AtOwnStart {
		return other
	}
	return asked
}
