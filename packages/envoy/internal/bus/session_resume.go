package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/id"
)

const SessionResumeSubjectPrefix = NotificationTopicPrefix + "envoy.resume."

func SessionResumeSubject(sessionID string) string {
	return SessionResumeSubjectPrefix + sessionID
}

// SessionResumeRecord is the floor that the end of a session's consumer left the session. Ends names
// the position that the record ends, and EndsAt is the stream's last sequence when that position was
// taken: a record of the session that is stored after EndsAt ended the session too, so the next create
// reads those records, and the lowest floor among them counts. FromFirst marks a floor that stands for
// the stream's first message, whose sequence can go down until the next create. A record of an older
// listener has none of the three, and is read alone.
type SessionResumeRecord struct {
	Floor     uint64 `json:"floor"`
	StreamID  string `json:"stream_id"`
	Ends      string `json:"ends,omitempty"`
	EndsAt    uint64 `json:"ends_at,omitempty"`
	FromFirst bool   `json:"from_first,omitempty"`
}

type storedResumeRecord struct {
	SessionResumeRecord
	sequence uint64
}

func (r storedResumeRecord) endedAfter(held *heldStart) bool {
	return held == nil || r.sequence > held.StreamEnd || held.ID != "" && r.Ends == held.ends()
}

const (
	lastRecordWait    = 400 * time.Millisecond
	restartRecordWait = time.Second
	recordWalkWait    = time.Second
	recordWalkMost    = 16
	callsAfterTheWalk = 3
)

type endedPosition struct {
	floor     uint64
	ends      string
	streamEnd uint64
	held      *heldStart
}

func consumerPosition(floor uint64, created time.Time) endedPosition {
	return endedPosition{floor: floor, ends: fmt.Sprintf("consumer/%s/%d", created.UTC().Format(time.RFC3339Nano), floor), streamEnd: math.MaxUint64}
}

func (h heldStart) ends() string { return "start/" + h.ID }

func (h heldStart) position() endedPosition {
	return endedPosition{floor: h.Seq - 1, ends: h.ends(), streamEnd: h.StreamEnd, held: &h}
}

func (s *SessionConsumers) recordFreshFloor(ctx context.Context, sessionID string, floor uint64, created time.Time) (uint64, error) {
	recorded, fromLast, err := s.recordResumeFloor(ctx, sessionID, consumerPosition(floor, created))
	if fromLast {
		return 0, err
	}
	return recorded, err
}

func (s *SessionConsumers) recordResumeFloor(ctx context.Context, sessionID string, position endedPosition) (floor uint64, markOfTheLast bool, err error) {
	state, err := s.streamState(ctx)
	if err != nil {
		return 0, false, err
	}
	record := SessionResumeRecord{Floor: position.floor, StreamID: state.id, Ends: position.ends, EndsAt: min(position.streamEnd, state.lastSeq)}
	var last storedResumeRecord
	if position.held != nil {
		last = s.lastRecordWithin(ctx, sessionID, state.id)
		if last.sequence > 0 && last.endedAfter(position.held) {
			record.Floor, record.FromFirst = min(record.Floor, last.Floor), last.FromFirst
		}
	}
	state, pastTheEnd, err := s.pastStreamEnd(ctx, sessionID, state, record.Floor+1)
	if err != nil {
		return 0, false, err
	}
	if pastTheEnd {
		record.Floor, record.FromFirst = state.firstStart()-1, true
	} else if position.held == nil {
		last = s.lastRecordWithin(ctx, sessionID, state.id)
	}
	if last.sequence > 0 && last.Ends == record.Ends {
		markOfTheLast = last.FromFirst && !record.FromFirst
		record.Floor, record.EndsAt, record.FromFirst = min(record.Floor, last.Floor), min(record.EndsAt, last.EndsAt), record.FromFirst || last.FromFirst
	}
	if err := s.storeResumeRecord(ctx, sessionID, record, nil); err != nil {
		return 0, false, err
	}
	if pastTheEnd {
		s.logger.Warn("session resume floor past the stream's end, recorded at the sequence before the stream's first",
			slog.String("session_id", sessionID),
			slog.Uint64("floor", position.floor),
			slog.Uint64("recorded_floor", record.Floor),
			slog.Uint64("stream_last_seq", state.lastSeq),
			slog.String("stream_id", state.id))
	}
	return record.Floor, markOfTheLast, nil
}

func (s *SessionConsumers) storeResumeRecord(ctx context.Context, sessionID string, record SessionResumeRecord, condition nats.Header) error {
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	s.pendingMu.Lock()
	fault := s.recordFault
	s.pendingMu.Unlock()
	if fault != nil {
		err = fault(sessionID)
	}
	if err == nil {
		header := msgIDHeader(id.New())
		maps.Copy(header, condition)
		_, err = s.client.publishStoredRaw(ctx, SessionResumeSubject(sessionID), data, header)
	}
	if err != nil {
		return fmt.Errorf("bus: record the resume floor of session %q: %w", sessionID, err)
	}
	return nil
}

func (s *SessionConsumers) recordRestart(ctx context.Context, sessionID string, cause recreateCause, info *jetstream.ConsumerInfo, stream *streamRead) (streamEnd uint64) {
	within, cancel := s.client.ownClock().WithTimeout(ctx, restartRecordWait)
	defer cancel()
	floor, past := ackFloor(info), false
	streamEnd = floor
	state, err := stream.wait(within)
	if err == nil {
		streamEnd = state.lastSeq
		state, past, err = s.pastStreamEnd(within, sessionID, state, max(floor, info.Delivered.Stream)+1)
	}
	if err == nil && !past {
		position := consumerPosition(floor, info.Created)
		err = s.storeRestartRecord(within, sessionID, SessionResumeRecord{Floor: floor, StreamID: state.id, Ends: position.ends, EndsAt: streamEnd})
	}
	if err != nil && ctx.Err() == nil {
		s.logger.Warn("a relay restart deletes the session's consumer without a record of its floor",
			slog.String("session_id", sessionID),
			slog.String("cause", string(cause)),
			slog.Uint64("floor", floor),
			slog.String("error", err.Error()))
	}
	return streamEnd
}

func (s *SessionConsumers) storeRestartRecord(ctx context.Context, sessionID string, record SessionResumeRecord) error {
	store := func() error {
		last, err := s.lastResumeRecord(ctx, sessionID)
		if err != nil {
			return err
		}
		if last.StreamID == record.StreamID && (last.FromFirst || last.Floor <= record.Floor) {
			return nil
		}
		return s.storeResumeRecord(ctx, sessionID, record, expectLastSubjectSequence(last.sequence))
	}
	err := store()
	if preconditionLost(err) {
		err = store()
	}
	return err
}

func (s *SessionConsumers) lastRecordWithin(ctx context.Context, sessionID, streamID string) storedResumeRecord {
	ctx, cancel := s.client.ownClock().WithTimeout(ctx, lastRecordWait)
	defer cancel()
	last, err := s.lastResumeRecord(ctx, sessionID)
	if err != nil {
		s.logger.Warn("a session's last resume record could not be read, and the session's start or its floor is settled without it",
			slog.String("session_id", sessionID), slog.String("error", err.Error()))
	}
	if err != nil || last.StreamID != streamID {
		return storedResumeRecord{}
	}
	return last
}

func (s *SessionConsumers) lowerToRecords(ctx context.Context, sessionID string, start, first uint64, last storedResumeRecord, held *heldStart, pace time.Duration) uint64 {
	switch {
	case start <= first:
		return start
	case last.FromFirst:
		return first
	case last.Ends == "":
		return start
	}
	limit := recordWalkWait
	if deadline, ok := ctx.Deadline(); ok {
		limit = min(limit, deadline.Sub(s.client.ownClock().Now())-callsAfterTheWalk*pace)
	}
	ctx, cancel := s.client.ownClock().WithTimeout(ctx, limit)
	defer cancel()
	next, err := last.EndsAt+1, ctx.Err()
	for read := 0; ; read++ {
		if err == nil && read == recordWalkMost {
			err = fmt.Errorf("more than %d records", recordWalkMost)
		}
		var stored StoredMessage
		if err == nil {
			stored, err = s.client.NextStoredMessage(ctx, SessionResumeSubject(sessionID), next)
		}
		switch {
		case errors.Is(err, nats.ErrMsgNotFound), err == nil && stored.Sequence >= last.sequence:
			return start
		case err != nil:
			s.logger.Warn("a session consumer's create read only some of the session's resume records: the lowest floor among them counts",
				slog.String("session_id", sessionID), slog.Int("records_read", read), slog.String("reason", err.Error()))
			return start
		}
		next = stored.Sequence + 1
		record := storedResumeRecord{sequence: stored.Sequence}
		if json.Unmarshal(stored.Data, &record.SessionResumeRecord) != nil || record.StreamID != last.StreamID || !record.endedAfter(held) {
			continue
		}
		start = min(start, record.Floor+1)
		if record.FromFirst {
			return min(start, first)
		}
	}
}

// resumeFloor is the floor session sessionID's resume record holds (SessionResumeSubject), and
// whether the stream holds one that counts: a record naming an identity other than streamID, the
// stream's own, names sequences of a stream this one is not and is ignored, as is a session with
// no record at all, which is the ordinary answer (nats.ErrMsgNotFound) for a session whose
// consumer was never deleted. Any other failure of the read is returned.
func (s *SessionConsumers) resumeFloor(ctx context.Context, sessionID, streamID string) (uint64, bool, error) {
	last, err := s.lastResumeRecord(ctx, sessionID)
	if err != nil || last.sequence == 0 || last.StreamID != streamID {
		return 0, false, err
	}
	return last.Floor, true, nil
}

func (s *SessionConsumers) lastResumeRecord(ctx context.Context, sessionID string) (storedResumeRecord, error) {
	stored, err := s.client.LastStoredMessage(ctx, SessionResumeSubject(sessionID))
	if errors.Is(err, nats.ErrMsgNotFound) {
		return storedResumeRecord{}, nil
	}
	if err != nil {
		return storedResumeRecord{}, fmt.Errorf("bus: read the resume record of session %q: %w", sessionID, err)
	}
	last := storedResumeRecord{sequence: stored.Sequence}
	if err := json.Unmarshal(stored.Data, &last.SessionResumeRecord); err != nil {
		return storedResumeRecord{}, fmt.Errorf("bus: read the resume record of session %q: %w", sessionID, err)
	}
	return last, nil
}
