package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/id"
)

const SessionResumeSubjectPrefix = NotificationTopicPrefix + "envoy.resume."

func SessionResumeSubject(sessionID string) string {
	return SessionResumeSubjectPrefix + sessionID
}

// SessionResumeRecord is the floor a delete of a session's consumer left the session. ConsumerRead
// says that the delete read the consumer itself, not a listing of its caller or a start in memory.
// Such a record, stored after a relay restart saved its start, says what became of that start, so
// the next create passes the saved start over. A record without it, an older listener's among them,
// only lowers a start.
type SessionResumeRecord struct {
	Floor        uint64 `json:"floor"`
	StreamID     string `json:"stream_id"`
	ConsumerRead bool   `json:"consumer_read,omitempty"`
}

type storedResumeRecord struct {
	SessionResumeRecord
	sequence uint64
}

func (s *SessionConsumers) recordResumeFloorAt(ctx context.Context, sessionID string, floor uint64) (uint64, error) {
	return s.recordResumeFloor(ctx, sessionID, floor, math.MaxUint64, false)
}

func (s *SessionConsumers) recordResumeFloor(ctx context.Context, sessionID string, floor, atMost uint64, consumerRead bool) (uint64, error) {
	state, err := s.streamState(ctx)
	if err != nil {
		return 0, err
	}
	state, pastTheEnd, err := s.pastStreamEnd(ctx, sessionID, state, floor+1)
	if err != nil {
		return 0, err
	}
	recorded := floor
	if pastTheEnd {
		recorded = state.firstStart() - 1
	}
	recorded = min(recorded, atMost)
	record, err := json.Marshal(SessionResumeRecord{Floor: recorded, StreamID: state.id, ConsumerRead: consumerRead})
	if err != nil {
		return 0, err
	}
	s.pendingMu.Lock()
	fault := s.recordFault
	s.pendingMu.Unlock()
	if fault != nil {
		err = fault(sessionID)
	}
	if err == nil {
		_, err = s.client.publishStoredRaw(ctx, SessionResumeSubject(sessionID), record, msgIDHeader(id.New()))
	}
	if err != nil {
		return 0, fmt.Errorf("bus: record the resume floor of session %q: %w", sessionID, err)
	}
	if pastTheEnd {
		s.logger.Warn("session resume floor past the stream's end, recorded at the sequence before the stream's first",
			slog.String("session_id", sessionID),
			slog.Uint64("floor", floor),
			slog.Uint64("recorded_floor", recorded),
			slog.Uint64("stream_last_seq", state.lastSeq),
			slog.String("stream_id", state.id))
	}
	return recorded, nil
}

func (s *SessionConsumers) resumeFloor(ctx context.Context, sessionID, streamID string) (uint64, bool, error) {
	record, recorded, err := s.resumeRecord(ctx, sessionID, streamID)
	return record.Floor, recorded, err
}

func (s *SessionConsumers) resumeRecord(ctx context.Context, sessionID, streamID string) (storedResumeRecord, bool, error) {
	stored, err := s.client.LastStoredMessage(ctx, SessionResumeSubject(sessionID))
	if errors.Is(err, nats.ErrMsgNotFound) {
		return storedResumeRecord{}, false, nil
	}
	if err != nil {
		return storedResumeRecord{}, false, fmt.Errorf("bus: read the resume record of session %q: %w", sessionID, err)
	}
	record := storedResumeRecord{sequence: stored.Sequence}
	if err := json.Unmarshal(stored.Data, &record.SessionResumeRecord); err != nil {
		return storedResumeRecord{}, false, fmt.Errorf("bus: read the resume record of session %q: %w", sessionID, err)
	}
	if record.StreamID != streamID {
		return storedResumeRecord{}, false, nil
	}
	return record, true, nil
}
