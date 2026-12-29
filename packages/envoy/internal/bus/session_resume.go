package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/id"
)

const SessionResumeSubjectPrefix = NotificationTopicPrefix + "envoy.resume."

func SessionResumeSubject(sessionID string) string {
	return SessionResumeSubjectPrefix + sessionID
}

// SessionResumeRecord is what the delete of a session's consumer leaves for the next one. HandedOut is the last sequence
// that the deleted one can have handed out, where that is past its floor.
type SessionResumeRecord struct {
	Floor     uint64 `json:"floor"`
	StreamID  string `json:"stream_id"`
	HandedOut uint64 `json:"handed_out,omitempty"`
}

func (s *SessionConsumers) recordResumeFloorAt(ctx context.Context, sessionID string, floor uint64) (uint64, error) {
	return s.recordResumeAt(ctx, sessionID, floor, 0)
}

func (s *SessionConsumers) recordResumeAt(ctx context.Context, sessionID string, floor, handedOut uint64) (uint64, error) {
	state, err := s.streamState(ctx)
	if err != nil {
		return 0, err
	}
	state, pastTheEnd, err := s.pastStreamEnd(ctx, sessionID, state, floor+1)
	if err != nil {
		return 0, err
	}
	recorded := floor
	handedOut = min(handedOut, state.lastSeq)
	if pastTheEnd {
		recorded = state.firstStart() - 1
	}
	if pastTheEnd || handedOut <= recorded {
		handedOut = 0
	}
	record, err := json.Marshal(SessionResumeRecord{Floor: recorded, StreamID: state.id, HandedOut: handedOut})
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

// resumeFloor is the floor session sessionID's resume record holds (SessionResumeSubject), and
// whether the stream holds one that counts: a record naming an identity other than streamID, the
// stream's own, names sequences of a stream this one is not and is ignored, as is a session with
// no record at all, which is the ordinary answer (nats.ErrMsgNotFound) for a session whose
// consumer was never deleted. Any other failure of the read is returned, and the create that read
// it fails rather than create a consumer that could skip every message stored since the floor:
// both creates that read the record, one at start 0 and one at a caller's start (a pending start
// reads none), fail when the read fails (SessionConsumers.create). A registration is then refused
// 503 (cmd/listener sessionDelivery.refused): consumer_error, no_grant where the server refused
// the read for want of a grant, or the bus-unavailable 503 where the read failed as
// ErrReconnecting or ErrRequestLostWithConnection. Its next heartbeat tries again; a repair logs the failure
// (cmd/listener repairRegistered).
func (s *SessionConsumers) resumeFloor(ctx context.Context, sessionID, streamID string) (uint64, bool, error) {
	record, recorded, err := s.resumeRecordBy(ctx, sessionID, streamID, s.client.LastStoredMessage)
	return record.Floor, recorded, err
}

type lastStoredRead func(ctx context.Context, subject string) (StoredMessage, error)

func (s *SessionConsumers) resumeRecordBy(ctx context.Context, sessionID, streamID string, last lastStoredRead) (SessionResumeRecord, bool, error) {
	stored, err := last(ctx, SessionResumeSubject(sessionID))
	if errors.Is(err, nats.ErrMsgNotFound) {
		return SessionResumeRecord{}, false, nil
	}
	if err != nil {
		return SessionResumeRecord{}, false, fmt.Errorf("bus: read the resume record of session %q: %w", sessionID, err)
	}
	var record SessionResumeRecord
	if err := json.Unmarshal(stored.Data, &record); err != nil {
		return SessionResumeRecord{}, false, fmt.Errorf("bus: read the resume record of session %q: %w", sessionID, err)
	}
	if record.StreamID != streamID {
		return SessionResumeRecord{}, false, nil
	}
	return record, true, nil
}
