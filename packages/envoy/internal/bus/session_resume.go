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
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/id"
)

const SessionResumeSubjectPrefix = NotificationTopicPrefix + "envoy.resume."

func SessionResumeSubject(sessionID string) string {
	return SessionResumeSubjectPrefix + sessionID
}

// SessionResumeRecord is what the delete of a session's consumer leaves for the next one. HandedOut is the last sequence that
// the deleted one can have handed out, past its floor; a restart's record (Restart) holds the record it covers (Prior).
type SessionResumeRecord struct {
	Floor     uint64               `json:"floor"`
	StreamID  string               `json:"stream_id"`
	HandedOut uint64               `json:"handed_out,omitempty"`
	Since     time.Time            `json:"since,omitzero"`
	Restart   string               `json:"restart,omitempty"`
	Created   time.Time            `json:"consumer_created,omitzero"`
	Prior     *SessionResumeRecord `json:"prior,omitempty"`
}

// Counts reports whether a consumer that is made at now in the stream named streamID starts from r.
func (r SessionResumeRecord) Counts(streamID string, now time.Time) bool {
	return r.StreamID == streamID && (r.Since.IsZero() || now.Sub(r.Since) < streamDuplicateWindow)
}

func (s *SessionConsumers) recordResumeFloorAt(ctx context.Context, sessionID string, floor uint64, created time.Time) (uint64, error) {
	s.forgetFormerEnd(sessionID, created)
	return s.recordDeregisteredFloor(ctx, sessionID, floor, handedOut{}, created, false)
}

func (s *SessionConsumers) recordDeregisteredFloor(ctx context.Context, sessionID string, floor uint64, handed handedOut, created time.Time, pastEnd bool) (uint64, error) {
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
	record := SessionResumeRecord{Floor: floor, HandedOut: handed.through(state.lastSeq), Created: created}
	recorded, _, err := s.writeResumeFloor(ctx, sessionID, record, state, pastTheEnd, 0)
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

func (s *SessionConsumers) writeResumeFloor(ctx context.Context, sessionID string, record SessionResumeRecord, state sessionStreamState, pastTheEnd bool, over uint64) (uint64, uint64, error) {
	record.StreamID = state.id
	if pastTheEnd {
		record.Floor = state.firstStart() - 1
	}
	if pastTheEnd || record.HandedOut <= record.Floor {
		record.HandedOut = 0
	}
	data, err := json.Marshal(record)
	if err != nil {
		return 0, 0, err
	}
	s.pendingMu.Lock()
	fault := s.recordFault
	s.pendingMu.Unlock()
	if fault != nil {
		err = fault(sessionID)
	}
	header := msgIDHeader(physicalMessageID(id.New()))
	if record.Restart != "" {
		maps.Copy(header, expectLastSubjectSequence(over))
	}
	var ack StoredAck
	if err == nil {
		ack, err = s.client.publishStoredRaw(ctx, SessionResumeSubject(sessionID), data, header)
	}
	if err != nil {
		return 0, 0, fmt.Errorf("bus: record the resume floor of session %q: %w", sessionID, err)
	}
	return record.Floor, ack.Sequence, nil
}

var errResumeRecordMoved = errors.New("bus: the session's resume record was written by another since the restart read it")

type restartRecord struct {
	at    uint64
	mark  string
	prior *SessionResumeRecord
}

func (s *SessionConsumers) recordRestartFloor(ctx context.Context, sessionID, name string, info *jetstream.ConsumerInfo, judged *judgedEnd, pastEnd bool, startOf string) (bool, error) {
	floor := ackFloor(info)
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
	written := SessionResumeRecord{Floor: floor, HandedOut: handedOutOfConsumer(info).through(state.lastSeq), Restart: record.mark, Created: info.Created, Prior: record.prior}
	if _, record.at, err = s.writeResumeFloor(ctx, sessionID, written, state, pastTheEnd, last.Sequence); err != nil {
		if preconditionLost(err) {
			err = fmt.Errorf("%w: %w", errResumeRecordMoved, err)
		}
		return pastTheEnd, err
	}
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	if s.restartRecords == nil {
		s.restartRecords = map[string]restartRecord{}
	}
	s.restartRecords[name] = record
	return pastTheEnd, nil
}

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

func (s *SessionConsumers) pendingOrOpenStart(ctx context.Context, sessionID, name string, stream func(context.Context) (sessionStreamState, error)) (uint64, bool, error) {
	if pending, ok := s.pendingStart(name); ok {
		return pending, true, nil
	}
	last, err := s.client.LastStoredMessage(ctx, SessionResumeSubject(sessionID))
	if errors.Is(err, nats.ErrMsgNotFound) {
		return 0, false, nil
	}
	var open SessionResumeRecord
	if err == nil {
		err = json.Unmarshal(last.Data, &open)
	}
	if err != nil {
		return 0, false, fmt.Errorf("bus: read the resume record of session %q: %w", sessionID, err)
	}
	if open.Restart == "" {
		return 0, false, nil
	}
	state, err := stream(ctx)
	if err != nil || !open.Counts(state.id, s.client.ownClock().Now()) {
		return 0, false, err
	}
	s.forgetFormerEnd(sessionID, open.Created)
	s.setPendingStart(name, open.Floor+1)
	s.setHandedOut(name, handedOut{last: open.HandedOut})
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	if s.restartRecords == nil {
		s.restartRecords = map[string]restartRecord{}
	}
	s.restartRecords[name] = restartRecord{at: last.Sequence, mark: open.Restart, prior: open.Prior}
	return open.Floor + 1, true, nil
}

// resumeFloor is the floor session sessionID's resume record holds (SessionResumeSubject), and
// whether the stream holds one that counts: a record naming an identity other than streamID, the
// stream's own, names sequences of a stream this one is not and is ignored, as is a session with
// no record at all, which is the ordinary answer (nats.ErrMsgNotFound) for a session whose
// consumer was never deleted. Any other failure of the read is returned, and the create that read
// it fails rather than create a consumer that could skip every message stored since the floor:
// both creates that read the record, one at start 0 and one at a caller's start (a pending start
// reads none), fail when the read fails (SessionConsumers.create). So does a fresh mode's create
// that meets an old end this listener remembers: it reads the record only to learn whether another
// listener's consumer, made since, already settled that end (forgetFormerEnd). A registration is then refused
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
	s.forgetFormerEnd(sessionID, record.Created)
	if !record.Counts(streamID, s.client.ownClock().Now()) {
		return SessionResumeRecord{}, false, nil
	}
	return record, true, nil
}
