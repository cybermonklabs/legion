package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"time"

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
	// Since is when the record that this one puts back was first written, from which its life
	// counts; a record written new has none, and the stream ages it by its own stored time.
	Since time.Time `json:"since,omitzero"`
	// Restart is a mark on a relay restart's record, by which the restart knows its own again.
	Restart string `json:"restart,omitempty"`
}

func (s *SessionConsumers) recordResumeFloorAt(ctx context.Context, sessionID string, floor uint64) (uint64, error) {
	return s.recordDeregisteredFloor(ctx, sessionID, floor, false)
}

// recordDeregisteredFloor is recordResumeFloorAt where pastEnd says that a restart already found
// floor+1 past the stream's end, which the messages stored since would hide.
func (s *SessionConsumers) recordDeregisteredFloor(ctx context.Context, sessionID string, floor uint64, pastEnd bool) (uint64, error) {
	state, err := s.streamState(ctx)
	if err != nil {
		return 0, err
	}
	pastTheEnd := pastEnd
	if !pastTheEnd {
		if state, pastTheEnd, err = s.pastStreamEnd(ctx, sessionID, state, floor+1); err != nil {
			return 0, err
		}
	}
	recorded, _, err := s.writeResumeFloor(ctx, sessionID, floor, state, pastTheEnd, "", 0)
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

// writeResumeFloor writes the record and returns the floor written and the stream sequence it was
// stored at. A restart's write, which mark names, holds only while the session's last record is the
// one at sequence over (0 for none); a deregistration's, with no mark, always holds.
func (s *SessionConsumers) writeResumeFloor(ctx context.Context, sessionID string, floor uint64, state sessionStreamState, pastTheEnd bool, mark string, over uint64) (uint64, uint64, error) {
	recorded := floor
	if pastTheEnd {
		recorded = state.firstStart() - 1
	}
	record, err := json.Marshal(SessionResumeRecord{Floor: recorded, StreamID: state.id, Restart: mark})
	if err != nil {
		return 0, 0, err
	}
	s.pendingMu.Lock()
	fault := s.recordFault
	s.pendingMu.Unlock()
	if fault != nil {
		err = fault(sessionID)
	}
	header := msgIDHeader(id.New())
	if mark != "" {
		maps.Copy(header, expectLastSubjectSequence(over))
	}
	var ack StoredAck
	if err == nil {
		ack, err = s.client.publishStoredRaw(ctx, SessionResumeSubject(sessionID), record, header)
	}
	if err != nil {
		return 0, 0, fmt.Errorf("bus: record the resume floor of session %q: %w", sessionID, err)
	}
	return recorded, ack.Sequence, nil
}

// errResumeRecordMoved is a restart's write that another writer's record came before.
var errResumeRecordMoved = errors.New("bus: the session's resume record was written by another since the restart read it")

// restartRecord is what a relay restart keeps of the record it wrote before its delete: at is the
// stream sequence it was stored at, mark its Restart, and prior the record to put back, nil where
// there is none.
type restartRecord struct {
	at    uint64
	mark  string
	prior *SessionResumeRecord
}

// recordRestartFloor writes the floor of a restart that is about to delete the consumer name, and
// keeps what takeBackRestartRecord needs. judged, where set, is the read that already found the
// restart's position past the stream's end, and pastEnd says an earlier attempt found it so. It
// returns whether the position is past the end: its own record moves the end, so the create that
// follows cannot judge that again.
func (s *SessionConsumers) recordRestartFloor(ctx context.Context, sessionID, name string, floor uint64, judged *judgedEnd, pastEnd bool) (bool, error) {
	last, err := s.client.LastStoredMessage(ctx, SessionResumeSubject(sessionID))
	if err != nil && !errors.Is(err, nats.ErrMsgNotFound) {
		return false, fmt.Errorf("bus: read the resume record of session %q: %w", sessionID, err)
	}
	var covered SessionResumeRecord
	if last.Sequence > 0 {
		if err := json.Unmarshal(last.Data, &covered); err != nil {
			return false, fmt.Errorf("bus: read the resume record of session %q: %w", sessionID, err)
		}
	}
	record := restartRecord{mark: id.New()}
	s.pendingMu.Lock()
	held, ok := s.restartRecords[name]
	s.pendingMu.Unlock()
	switch {
	case ok && covered.Restart == held.mark:
		// An earlier restart's record that no create has taken back covers the one to put back.
		record.prior = held.prior
	case last.Sequence > 0 && covered.Restart == "":
		if covered.Since.IsZero() {
			covered.Since = last.Time
		}
		record.prior = &covered
	}
	// Another restart's record that was left behind is put back by no one.
	var state sessionStreamState
	pastTheEnd := judged != nil || pastEnd
	if judged != nil {
		state = judged.read
	} else {
		if state, err = s.streamState(ctx); err != nil {
			return false, err
		}
		if !pastTheEnd {
			if state, pastTheEnd, err = s.pastStreamEnd(ctx, sessionID, state, floor+1); err != nil {
				return false, err
			}
		}
	}
	if _, record.at, err = s.writeResumeFloor(ctx, sessionID, floor, state, pastTheEnd, record.mark, last.Sequence); err != nil {
		if preconditionLost(err) {
			err = fmt.Errorf("%w: %w", errResumeRecordMoved, err)
		}
		return false, err
	}
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	if s.restartRecords == nil {
		s.restartRecords = map[string]restartRecord{}
	}
	s.restartRecords[name] = record
	return pastTheEnd, nil
}

// takeBackRestartRecord puts the session's resume record back as the restart found it, now that
// the consumer exists again: left behind, the restart's floor would hand a later create every
// message since it. A failure leaves the floor, which costs repeats alone. It returns read, a
// reading of the stream's last sequence, moved up to the write where the reading already held the
// restart's record; a reading made before that record stays as it was.
func (s *SessionConsumers) takeBackRestartRecord(ctx context.Context, sessionID, name string, read uint64) uint64 {
	s.pendingMu.Lock()
	record, ok := s.restartRecords[name]
	delete(s.restartRecords, name)
	s.pendingMu.Unlock()
	if !ok {
		return read
	}
	at, err := s.putBackResumeRecord(ctx, sessionID, record)
	if err != nil {
		s.logger.Warn("session resume record of a finished restart not taken back; a later create of the consumer can repeat messages",
			slog.String("session_id", sessionID), slog.Any("error", err))
	}
	if at != 0 && read >= record.at {
		return at
	}
	return read
}

// putBackResumeRecord writes what record covered over the restart's own record, where that is still
// the session's last: a record another wrote since stays, also one that took the same sequence
// after a loss of the stream. It returns the sequence it wrote, 0 where it wrote nothing.
func (s *SessionConsumers) putBackResumeRecord(ctx context.Context, sessionID string, record restartRecord) (uint64, error) {
	subject := SessionResumeSubject(sessionID)
	last, err := s.client.LastStoredMessage(ctx, subject)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var current SessionResumeRecord
	if err := json.Unmarshal(last.Data, &current); err != nil {
		return 0, err
	}
	if current.Restart != record.mark {
		return 0, nil
	}
	// A record naming no stream counts for none (resumeFloor), as no record does.
	var back SessionResumeRecord
	if record.prior != nil {
		back = *record.prior
	}
	data, err := json.Marshal(back)
	if err != nil {
		return 0, err
	}
	ack, err := s.client.publishStoredRaw(ctx, subject, data, expectLastSubjectSequence(last.Sequence))
	if preconditionLost(err) {
		return 0, nil
	}
	return ack.Sequence, err
}

func (s *SessionConsumers) forgetRestartRecord(name string) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	delete(s.restartRecords, name)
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
	// A record put back is older than the stream's time for it says, so its life is counted here.
	if record.StreamID != streamID || !record.Since.IsZero() && s.client.ownClock().Now().Sub(record.Since) >= streamDuplicateWindow {
		return 0, false, nil
	}
	return record.Floor, true, nil
}
