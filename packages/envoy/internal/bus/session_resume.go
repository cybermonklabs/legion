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

// SessionResumeRecord is what the delete of a session's consumer leaves for the next one. HandedOut is the last sequence
// that the deleted one can have handed out, where that is past its floor. Stay is the number of the stay that the
// deleted one served (SetReturns).
type SessionResumeRecord struct {
	Floor     uint64    `json:"floor"`
	StreamID  string    `json:"stream_id"`
	HandedOut uint64    `json:"handed_out,omitempty"`
	Since     time.Time `json:"since,omitzero"`
	Restart   string    `json:"restart,omitempty"`
	Created   time.Time `json:"consumer_created,omitzero"`
	Stay      uint64    `json:"stay,omitempty"`

	ofReturn bool
}

// Counts reports whether a consumer that is made at now in the stream named streamID starts from r.
func (r SessionResumeRecord) Counts(streamID string, now time.Time) bool {
	return r.StreamID == streamID && (r.Since.IsZero() || now.Sub(r.Since) < streamDuplicateWindow)
}

func (s *SessionConsumers) recordResumeFloorAt(ctx context.Context, sessionID string, floor uint64, created time.Time) (uint64, error) {
	s.forgetFormerEnd(sessionID, created)
	return s.recordDeregisteredFloor(ctx, sessionID, floor, handedOut{stay: s.stayHeld(sessionID)}, created, false)
}

func (s *SessionConsumers) recordDeregisteredFloor(ctx context.Context, sessionID string, floor uint64, handed handedOut, created time.Time, pastEnd bool) (uint64, error) {
	return s.recordFloorOver(ctx, sessionID, floor, handed, created, pastEnd, 0)
}

func (s *SessionConsumers) recordFloorOver(ctx context.Context, sessionID string, floor uint64, handed handedOut, created time.Time, pastEnd bool, over uint64) (uint64, error) {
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
	record := SessionResumeRecord{Floor: floor, HandedOut: handed.through(state.lastSeq), Created: created, Stay: handed.stay}
	recorded, err := s.writeResumeFloor(ctx, sessionID, record, state, pastTheEnd, over)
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

func (s *SessionConsumers) writeResumeFloor(ctx context.Context, sessionID string, record SessionResumeRecord, state sessionStreamState, pastTheEnd bool, over uint64) (uint64, error) {
	record.StreamID = state.id
	if pastTheEnd {
		record.Floor = state.firstStart() - 1
	}
	if pastTheEnd || record.HandedOut <= record.Floor {
		record.HandedOut = 0
	}
	data, err := json.Marshal(record)
	if err != nil {
		return 0, err
	}
	header := msgIDHeader(physicalMessageID(id.New()))
	if record.Restart != "" || over > 0 {
		maps.Copy(header, expectLastSubjectSequence(over))
	}
	publish := s.aroundResumeRecordForTest(sessionID, func() (StoredAck, error) {
		return s.client.publishStoredRaw(ctx, SessionResumeSubject(sessionID), data, header)
	})
	if _, err := publish(); err != nil {
		return 0, fmt.Errorf("bus: record the resume floor of session %q: %w", sessionID, err)
	}
	return record.Floor, nil
}

var errResumeRecordMoved = errors.New("bus: the session's resume record was written by another since the restart read it")

type restartRecord struct {
	at     uint64
	mark   string
	prior  *SessionResumeRecord
	stored time.Time
}

// replacedConsumer is what a restart keeps of the consumer that it replaces: the floor that the next one
// starts after, when the consumer with that floor was created, and what was handed out before the next one.
type replacedConsumer struct {
	floor   uint64
	created time.Time
	handed  handedOut
}

func (s *SessionConsumers) recordRestartFloor(ctx context.Context, sessionID, name string, replaced replacedConsumer, start consumerStart) (bool, error) {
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
	pastTheEnd := start.judged != nil || start.pastEnd
	if start.judged != nil {
		state = start.judged.read
	} else {
		if state, err = s.streamState(ctx); err != nil {
			return false, err
		}
		pastTheEnd = pastTheEnd || start.streamID != "" && state.id != "" && state.id != start.streamID
		if !pastTheEnd {
			if state, pastTheEnd, err = s.pastStreamEnd(ctx, sessionID, state, replaced.floor+1); err != nil {
				return false, err
			}
		}
	}
	written := SessionResumeRecord{Floor: replaced.floor, HandedOut: replaced.handed.through(state.lastSeq), Restart: record.mark, Created: replaced.created, Stay: replaced.handed.stay}
	if _, err = s.writeResumeFloor(ctx, sessionID, written, state, pastTheEnd, last.Sequence); err != nil {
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

func (s *SessionConsumers) takeBackRestartRecord(ctx context.Context, sessionID, name string) {
	s.pendingMu.Lock()
	record, ok := s.restartRecords[name]
	delete(s.restartRecords, name)
	s.pendingMu.Unlock()
	if !ok {
		return
	}
	if err := s.putBackResumeRecord(ctx, sessionID, record); err != nil {
		s.logger.Warn("session resume record of a finished restart not taken back; a later create of the consumer can repeat messages",
			slog.String("session_id", sessionID), slog.Any("error", err))
	}
}

func (s *SessionConsumers) putBackResumeRecord(ctx context.Context, sessionID string, record restartRecord) error {
	subject := SessionResumeSubject(sessionID)
	last, err := s.client.LastStoredMessage(ctx, subject)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	var current SessionResumeRecord
	if err := json.Unmarshal(last.Data, &current); err != nil {
		return err
	}
	if current.Restart != record.mark {
		return nil
	}
	var back SessionResumeRecord
	if record.prior != nil {
		back = *record.prior
	}
	data, err := json.Marshal(back)
	if err != nil {
		return err
	}
	if _, err := s.client.publishStoredRaw(ctx, subject, data, expectLastSubjectSequence(last.Sequence)); !preconditionLost(err) {
		return err
	}
	return nil
}

func (s *SessionConsumers) forgetRestartRecord(name string) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	delete(s.restartRecords, name)
}

func (s *SessionConsumers) heldRestartMark(name string) string {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	return s.restartRecords[name].mark
}

const (
	restartMarkMetadataKey       = "envoy.restart_mark"
	restartMarkStreamMetadataKey = "envoy.restart_mark_stream"
)

func withRestartMark(metadata map[string]string, mark, stream string) map[string]string {
	if mark == "" {
		return metadata
	}
	metadata = maps.Clone(metadata)
	if metadata == nil {
		metadata = map[string]string{}
	}
	metadata[restartMarkMetadataKey] = mark
	if stream != "" {
		metadata[restartMarkStreamMetadataKey] = stream
	}
	return metadata
}

func madeFromMark(info *jetstream.ConsumerInfo, mark string) bool {
	return mark != "" && info.Config.Metadata[restartMarkMetadataKey] == mark
}

func standsOnAnotherStream(info *jetstream.ConsumerInfo, streamID string) bool {
	planned := info.Config.Metadata[restartMarkStreamMetadataKey]
	return planned != "" && streamID != planned
}

// resumeFloor is the floor session sessionID's resume record holds (SessionResumeSubject), and
// whether the stream holds one that counts: a record naming an identity other than streamID, the
// stream's own, names sequences of a stream this one is not and is ignored, as is a session with
// no record at all, which is the ordinary answer (nats.ErrMsgNotFound) for a session whose
// consumer was never deleted. Any other failure of the read is returned, and the create that read
// it fails rather than create a consumer that could skip every message stored since the floor:
// both creates that read the record, one at start 0 and one at a caller's start, fail when the read
// fails (SessionConsumers.create), and so does a registration's create that a pending start is held
// against the record for (latestPendingStart). So does a fresh mode's create that meets an old end
// this listener remembers: it reads the record only to learn whether another listener's consumer,
// made since, already settled that end (forgetFormerEnd). A registration is then refused
// 503 (cmd/listener sessionDelivery.refused): consumer_error, no_grant where the server refused
// the read for want of a grant, or the bus-unavailable 503 where the read failed as
// ErrReconnecting or ErrRequestLostWithConnection. Its next heartbeat tries again; a repair logs the failure
// (cmd/listener repairRegistered).
func (s *SessionConsumers) resumeFloor(ctx context.Context, sessionID, streamID string) (uint64, bool, error) {
	record, recorded, err := s.resumeRecordBy(ctx, sessionID, streamID, s.client.LastStoredMessage, s.returnOf(sessionID))
	return record.Floor, recorded, err
}

// RecordedStart is the start that sessionID's resume record gives a consumer that is made now in the
// stream named streamID: the sequence after the record's floor, and 0 where no record counts. The place
// at which the session came back (SetReturns) is no record here: its consumer can have gone on since.
// In the fresh naming mode it is always 0, since the session's selection record holds its place there.
func (s *SessionConsumers) RecordedStart(ctx context.Context, sessionID, streamID string) (uint64, error) {
	if s.fresh != nil {
		return 0, nil
	}
	record, recorded, err := s.resumeRecordBy(ctx, sessionID, streamID, s.client.LastStoredMessage, s.returnOf(sessionID))
	if err != nil || !recorded || record.ofReturn {
		return 0, err
	}
	return record.Floor + 1, nil
}

type lastStoredRead func(ctx context.Context, subject string) (StoredMessage, error)

func (s *SessionConsumers) resumeRecordBy(ctx context.Context, sessionID, streamID string, last lastStoredRead, back SessionReturn) (SessionResumeRecord, bool, error) {
	record, _, found, err := readResumeRecord(ctx, sessionID, last)
	if err != nil {
		return SessionResumeRecord{}, false, err
	}
	if !found {
		record, recorded := back.record(streamID)
		return record, recorded, nil
	}
	s.forgetFormerEnd(sessionID, record.Created)
	if !back.IsOf(record.Stay) || !record.Counts(streamID, s.client.ownClock().Now()) {
		record, recorded := back.record(streamID)
		return record, recorded, nil
	}
	return record, true, nil
}

func (s *SessionConsumers) restartMarkedRecord(ctx context.Context, sessionID string, stream func(context.Context) (sessionStreamState, error), back SessionReturn) (SessionResumeRecord, restartRecord, bool, error) {
	record, stored, found, err := readResumeRecord(ctx, sessionID, s.aroundRecordReadForTest(sessionID, s.client.LastStoredMessage))
	if err != nil || !found || record.Restart == "" || !back.IsOf(record.Stay) {
		return SessionResumeRecord{}, restartRecord{}, false, err
	}
	state, err := stream(ctx)
	if err != nil {
		return SessionResumeRecord{}, restartRecord{}, false, err
	}
	if state.id == "" || !record.Counts(state.id, s.client.ownClock().Now()) {
		return SessionResumeRecord{}, restartRecord{}, false, nil
	}
	return record, restartRecord{at: stored.Sequence, mark: record.Restart, stored: stored.Time}, true, nil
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
