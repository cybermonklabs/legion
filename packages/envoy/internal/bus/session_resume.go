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
	Floor    uint64    `json:"floor"`
	StreamID string    `json:"stream_id"`
	Since    time.Time `json:"since,omitzero"`
	Restart  string    `json:"restart,omitempty"`
}

func (s *SessionConsumers) recordResumeFloorAt(ctx context.Context, sessionID string, floor uint64) (uint64, error) {
	return s.recordDeregisteredFloor(ctx, sessionID, floor, false, 0)
}

func (s *SessionConsumers) recordDeregisteredFloor(ctx context.Context, sessionID string, floor uint64, pastEnd bool, over uint64) (uint64, error) {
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
	recorded, _, err := s.writeResumeFloor(ctx, sessionID, floor, state, pastTheEnd, "", over)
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
	if mark != "" || over > 0 {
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

var errResumeRecordMoved = errors.New("bus: the session's resume record was written by another since the restart read it")

type restartRecord struct {
	at     uint64
	mark   string
	prior  *SessionResumeRecord
	stored time.Time
}

func (s *SessionConsumers) recordRestartFloor(ctx context.Context, sessionID, name string, floor uint64, judged *judgedEnd, pastEnd bool, startOf string) (bool, error) {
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
		record.prior = held.prior
	case last.Sequence > 0 && covered.Restart == "":
		if covered.Since.IsZero() {
			covered.Since = last.Time
		}
		record.prior = &covered
	}
	var state sessionStreamState
	pastTheEnd := judged != nil || pastEnd
	if judged != nil {
		state = judged.read
	} else {
		if state, err = s.streamState(ctx); err != nil {
			return false, err
		}
		pastTheEnd = pastTheEnd || startOf != "" && state.id != "" && state.id != startOf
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
		return pastTheEnd, err
	}
	s.holdRestartRecord(name, record)
	return pastTheEnd, nil
}

func (s *SessionConsumers) holdRestartRecord(name string, record restartRecord) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	if s.restartRecords == nil {
		s.restartRecords = map[string]restartRecord{}
	}
	s.restartRecords[name] = record
}

func (s *SessionConsumers) takeBackRestartRecord(ctx context.Context, sessionID, name string, read uint64, made time.Time) uint64 {
	s.pendingMu.Lock()
	record, ok := s.restartRecords[name]
	delete(s.restartRecords, name)
	s.pendingMu.Unlock()
	if !ok || !record.stored.IsZero() && !made.After(record.stored) {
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

func (s *SessionConsumers) holdsRestartRecord(name string) bool {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	_, ok := s.restartRecords[name]
	return ok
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
	record, _, found, err := readResumeRecord(ctx, sessionID, last)
	if err != nil || !found || record.StreamID != streamID || !record.Since.IsZero() && s.client.ownClock().Now().Sub(record.Since) >= streamDuplicateWindow {
		return 0, false, err
	}
	return record.Floor, true, nil
}

func (s *SessionConsumers) restartMarkedFloor(ctx context.Context, sessionID string, stream func(context.Context) (sessionStreamState, error)) (floor uint64, mark restartRecord, marked bool, err error) {
	last := s.client.LastStoredMessage
	s.pendingMu.Lock()
	fault := s.recordReadFault
	s.pendingMu.Unlock()
	if fault != nil {
		last = func(ctx context.Context, subject string) (StoredMessage, error) {
			if err := fault(sessionID); err != nil {
				return StoredMessage{}, err
			}
			return s.client.LastStoredMessage(ctx, subject)
		}
	}
	record, stored, found, err := readResumeRecord(ctx, sessionID, last)
	if err != nil || !found || record.Restart == "" {
		return 0, restartRecord{}, false, err
	}
	state, err := stream(ctx)
	if err != nil {
		return 0, restartRecord{}, false, err
	}
	return record.Floor, restartRecord{at: stored.Sequence, mark: record.Restart, stored: stored.Time}, record.StreamID == state.id, nil
}

func readResumeRecord(ctx context.Context, sessionID string, last lastStoredRead) (SessionResumeRecord, StoredMessage, bool, error) {
	stored, err := last(ctx, SessionResumeSubject(sessionID))
	if errors.Is(err, nats.ErrMsgNotFound) {
		return SessionResumeRecord{}, StoredMessage{}, false, nil
	}
	if err != nil {
		return SessionResumeRecord{}, StoredMessage{}, false, fmt.Errorf("bus: read the resume record of session %q: %w", sessionID, err)
	}
	var record SessionResumeRecord
	if err := json.Unmarshal(stored.Data, &record); err != nil {
		return SessionResumeRecord{}, StoredMessage{}, false, fmt.Errorf("bus: read the resume record of session %q: %w", sessionID, err)
	}
	return record, stored, true, nil
}
