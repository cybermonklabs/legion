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
	recorded, _, err := s.writeResumeFloor(ctx, sessionID, floor, state, pastTheEnd)
	if err != nil {
		return 0, err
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

// writeResumeFloor writes the record and also returns the stream sequence it was stored at.
func (s *SessionConsumers) writeResumeFloor(ctx context.Context, sessionID string, floor uint64, state sessionStreamState, pastTheEnd bool) (uint64, uint64, error) {
	recorded := floor
	if pastTheEnd {
		recorded = state.firstStart() - 1
	}
	record, err := json.Marshal(SessionResumeRecord{Floor: recorded, StreamID: state.id})
	if err != nil {
		return 0, 0, err
	}
	s.pendingMu.Lock()
	fault := s.recordFault
	s.pendingMu.Unlock()
	if fault != nil {
		err = fault(sessionID)
	}
	var ack StoredAck
	if err == nil {
		ack, err = s.client.publishStoredRaw(ctx, SessionResumeSubject(sessionID), record, msgIDHeader(id.New()))
	}
	if err != nil {
		return 0, 0, fmt.Errorf("bus: record the resume floor of session %q: %w", sessionID, err)
	}
	return recorded, ack.Sequence, nil
}

// restartRecord is the resume record a relay restart wrote before its delete: at is the stream
// sequence it was stored at, prior the record it covered, empty where the session had none.
type restartRecord struct {
	at    uint64
	prior []byte
}

// recordRestartFloor writes the floor of a restart that is about to delete the consumer name, and
// keeps what takeBackRestartRecord needs. judged, where set, is the read that already found the
// restart's position past the stream's end.
func (s *SessionConsumers) recordRestartFloor(ctx context.Context, sessionID, name string, floor uint64, judged *judgedEnd) error {
	last, err := s.client.LastStoredMessage(ctx, SessionResumeSubject(sessionID))
	if err != nil && !errors.Is(err, nats.ErrMsgNotFound) {
		return fmt.Errorf("bus: read the resume record of session %q: %w", sessionID, err)
	}
	record := restartRecord{prior: last.Data}
	s.pendingMu.Lock()
	// An earlier restart's record that no create has taken back covers the one to put back.
	if held, ok := s.restartRecords[name]; ok && held.at == last.Sequence {
		record.prior = held.prior
	}
	s.pendingMu.Unlock()
	var state sessionStreamState
	pastTheEnd := judged != nil
	if pastTheEnd {
		state = judged.read
	} else {
		if state, err = s.streamState(ctx); err != nil {
			return err
		}
		if state, pastTheEnd, err = s.pastStreamEnd(ctx, sessionID, state, floor+1); err != nil {
			return err
		}
	}
	if _, record.at, err = s.writeResumeFloor(ctx, sessionID, floor, state, pastTheEnd); err != nil {
		return err
	}
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	if s.restartRecords == nil {
		s.restartRecords = map[string]restartRecord{}
	}
	s.restartRecords[name] = record
	return nil
}

// takeBackRestartRecord puts the session's resume record back as the restart found it, now that
// the consumer exists again: left behind, the restart's floor would hand a later create every
// message since it. The write holds only while the restart's record is still the subject's last,
// so a later one, a deregistration's, stays. A failure leaves the floor, which costs repeats alone.
// It returns read, a reading of the stream's last sequence, moved up to this write where the
// reading already held the restart's record; a reading made before that record stays as it was.
func (s *SessionConsumers) takeBackRestartRecord(ctx context.Context, sessionID, name string, read uint64) uint64 {
	s.pendingMu.Lock()
	record, ok := s.restartRecords[name]
	delete(s.restartRecords, name)
	s.pendingMu.Unlock()
	if !ok {
		return read
	}
	data := record.prior
	if len(data) == 0 {
		// A record naming no stream counts for none (resumeFloor), as no record does.
		data = []byte(`{"floor":0,"stream_id":""}`)
	}
	ack, err := s.client.publishStoredRaw(ctx, SessionResumeSubject(sessionID), data, expectLastSubjectSequence(record.at))
	if err != nil && !preconditionLost(err) {
		s.logger.Warn("session resume record of a finished restart not taken back; a later create of the consumer can repeat messages",
			slog.String("session_id", sessionID), slog.Any("error", err))
	}
	if err == nil && read >= record.at {
		return ack.Sequence
	}
	return read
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
	return s.resumeFloorBy(ctx, sessionID, streamID, s.client.LastStoredMessage)
}

type lastStoredRead func(ctx context.Context, subject string) (StoredMessage, error)

func (s *SessionConsumers) resumeFloorBy(ctx context.Context, sessionID, streamID string, last lastStoredRead) (uint64, bool, error) {
	stored, err := last(ctx, SessionResumeSubject(sessionID))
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
