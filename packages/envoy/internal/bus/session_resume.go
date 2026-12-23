// (listenerOwnStreamLanes, streamCarriedSubjects) where no filter built from the stream's subjects
// takes it (StreamSubjects), the listener's durable, whose filter takes every subject, acknowledges
// a record under it undelivered (cmd/listener's durableNeedsDelivery), no session may register a
// topic reaching it (ReachesPrivateStreamSubject, privateStreamSubjects) and no replay hands one
// out, and a record is no envelope at all, so a consumer that delivered one would have nothing to
// deliver. The listener alone writes it and reads it.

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

// SessionResumeSubjectPrefix begins the listener's resume lane (SessionResumeSubject).
const SessionResumeSubjectPrefix = NotificationTopicPrefix + "envoy.resume."

// SessionResumeSubject is the lane the listener records session sessionID's consumer resume floor
// on before it deletes that consumer (SessionConsumers.Delete), one message per session, read back
// when the consumer is created again, both for a create with no start and for one from a caller's
// start (SessionConsumers.Ensure, SessionConsumers.create): a create with no start of its own
// starts at the record's floor plus one, and a caller's start above that is lowered to it. A
// create at a pending start a restart left reads none. Without a record, a session that comes
// back with no resume point of its own may start at the stream's end and miss what was published
// while it was away, unless its stored interest row was stopped (SessionConsumers.create).
// A session that comes back with a resume point past the stream's end, which a
// consumer created at a clamped start leaves its client holding, would be clamped again, to the
// stream's first sequence, and handed again every message the stream holds on its filters, the
// ones it acked included.
//
// The record expires with the stream's own MaxAge (streamDuplicateWindow, 72 hours), which is the
// stream's retention, so a floor older than that named a sequence the stream no longer holds.
//
// The listener alone publishes under the prefix and reads it, no session may register a topic
// reaching it (ReachesPrivateStreamSubject), and no consumer of the notification stream delivers
// one: the stream carries the prefix (streamCarriedSubjects) where no filter built from the
// stream's subjects does (StreamSubjects), and the listener's durable acknowledges a record under
// it undelivered (cmd/listener's durableNeedsDelivery).
func SessionResumeSubject(sessionID string) string {
	return SessionResumeSubjectPrefix + sessionID
}

// SessionResumeRecord is the body of a session's resume record (SessionResumeSubject): the stream
// sequence up to which the session's consumer had every message acked when that consumer was
// deleted (ackFloor), or the sequence before the stream's first where that floor was past the
// stream's end (recordResumeFloorAt), and the identity of the stream those sequences belong to
// (StreamIDMetadataKey). A consumer created again for the session with no start of its own starts
// at Floor + 1, one created from a caller's start above Floor + 1 starts at Floor + 1 instead
// (SessionConsumers.create), and a record naming another stream's identity is ignored by both,
// since its sequences name messages of a stream this one is not.
type SessionResumeRecord struct {
	Floor    uint64 `json:"floor"`
	StreamID string `json:"stream_id"`
}

func (s *SessionConsumers) recordResumeFloorAt(ctx context.Context, sessionID string, floor uint64) (uint64, error) {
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
	record, err := json.Marshal(SessionResumeRecord{Floor: recorded, StreamID: state.id})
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
	stored, err := s.client.LastStoredMessage(ctx, SessionResumeSubject(sessionID))
	if errors.Is(err, nats.ErrMsgNotFound) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("bus: read the resume record of session %q: %w", sessionID, err)
	}
	var record SessionResumeRecord
	if err := json.Unmarshal(stored.Data, &record); err != nil {
		return 0, false, fmt.Errorf("bus: read the resume record of session %q: %w", sessionID, err)
	}
	if record.StreamID != streamID {
		return 0, false, nil
	}
	return record.Floor, true, nil
}
