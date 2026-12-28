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
// the stream's first message, whose sequence can go down until the next create. ConsumerCreated dates
// the position: it is when the consumer that reached it was created. Losses holds, oldest first, the
// stored time of one lost message for each loss of the stream's newest messages that the writer knows
// of. A position dated before the first message stored after a loss, and above that message, starts
// again at that message. A record of an older listener has none of the five: it is read alone, and its
// position counts as older than every loss.
type SessionResumeRecord struct {
	Floor           uint64   `json:"floor"`
	StreamID        string   `json:"stream_id"`
	Ends            string   `json:"ends,omitempty"`
	EndsAt          uint64   `json:"ends_at,omitempty"`
	FromFirst       bool     `json:"from_first,omitempty"`
	ConsumerCreated string   `json:"consumer_created,omitempty"`
	Losses          []string `json:"losses,omitempty"`
}

func recordTime(at time.Time) string {
	if at.IsZero() {
		return ""
	}
	return at.UTC().Format(time.RFC3339Nano)
}

func timeOf(recorded string) time.Time {
	at, _ := time.Parse(time.RFC3339Nano, recorded)
	return at
}

type storedResumeRecord struct {
	SessionResumeRecord
	sequence uint64
}

func (r storedResumeRecord) endedAfter(held *heldStart) bool {
	return held == nil || r.sequence > held.StreamEnd || held.ID != "" && r.Ends == held.ends()
}

func (r storedResumeRecord) start() datedStart {
	return datedStart{seq: r.Floor + 1, created: timeOf(r.ConsumerCreated)}
}

const (
	lastRecordWait    = 400 * time.Millisecond
	restartRecordWait = time.Second
	recordWalkWait    = time.Second
	recordWalkMost    = 16
	callsAfterTheWalk = 3

	callsAfterADeletesFloor   = 4
	callsAfterAFreshFloor     = 18
	callsAfterARestartsRecord = 10
	callsOfARestartsStore     = 3
)

type endedPosition struct {
	floor     uint64
	ends      string
	created   time.Time
	streamEnd uint64
	held      *heldStart
}

func consumerPosition(floor uint64, created time.Time) endedPosition {
	return endedPosition{floor: floor, ends: fmt.Sprintf("consumer/%s/%d", created.UTC().Format(time.RFC3339Nano), floor), created: created, streamEnd: math.MaxUint64}
}

func (h heldStart) ends() string { return "start/" + h.ID }

func (h heldStart) position() endedPosition {
	return endedPosition{floor: h.Seq - 1, ends: h.ends(), created: h.Created, streamEnd: h.StreamEnd, held: &h}
}

func (s *SessionConsumers) recordFreshFloor(ctx context.Context, sessionID string, floor uint64, created time.Time) (uint64, error) {
	recorded, fromLast, err := s.recordResumeFloor(ctx, sessionID, consumerPosition(floor, created), callsAfterAFreshFloor)
	if fromLast {
		return 0, err
	}
	return recorded, err
}

func (s *SessionConsumers) afterLosses(read sessionStreamState, held *heldStart) *heldStart {
	if held == nil {
		return nil
	}
	end := s.judge(read, false, held.StreamEnd+1, datedStart{held.StreamEnd + 1, held.Created})
	if !end.lost {
		return held
	}
	moved := *held
	moved.StreamEnd = end.start - 1
	return &moved
}

func (s *SessionConsumers) recordResumeFloor(ctx context.Context, sessionID string, position endedPosition, callsAfter int) (floor uint64, markOfTheLast bool, err error) {
	state, err := s.streamState(ctx)
	if err != nil {
		return 0, false, err
	}
	record := SessionResumeRecord{Floor: position.floor, StreamID: state.id, Ends: position.ends, EndsAt: min(position.streamEnd, state.lastSeq), ConsumerCreated: recordTime(position.created)}
	var last storedResumeRecord
	lower := func(held *heldStart) {
		if last.sequence == 0 || held == nil || !last.endedAfter(held) {
			return
		}
		if last.Floor < record.Floor {
			record.Floor, record.ConsumerCreated = last.Floor, last.ConsumerCreated
		}
		record.FromFirst = last.FromFirst
	}
	if position.held != nil {
		last = s.lastRecordWithin(ctx, sessionID, state.id)
		lower(position.held)
	}
	state, pastTheEnd, err := s.pastStreamEnd(ctx, sessionID, state, record.Floor+1)
	if err != nil {
		return 0, false, err
	}
	if position.held == nil && !pastTheEnd {
		last = s.lastRecordWithin(ctx, sessionID, state.id)
	}
	s.awaitLossCheck(ctx, callsAfter, lossCheckWait)
	lower(s.afterLosses(state, position.held))
	judged := s.judge(state, pastTheEnd, record.Floor+1, datedStart{position.floor + 1, position.created}, datedStart{record.Floor + 1, timeOf(record.ConsumerCreated)})
	if judged.clamped() && !judged.lost {
		record.FromFirst = true
	}
	record.Floor = judged.start - 1
	if last.sequence > 0 && last.Ends == record.Ends {
		markOfTheLast = last.FromFirst && !record.FromFirst
		record.Floor, record.EndsAt, record.FromFirst = min(record.Floor, last.Floor), min(record.EndsAt, last.EndsAt), record.FromFirst || last.FromFirst
	}
	if err := s.storeResumeRecord(ctx, sessionID, record, nil); err != nil {
		return 0, false, err
	}
	s.logLoss("session resume floor moved by a loss of the stream's newest messages", sessionID, judged)
	if judged.clamped() {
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
	record.Losses = s.carriedLosses()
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

func (s *SessionConsumers) recordRestart(ctx context.Context, sessionID string, cause recreateCause, info *jetstream.ConsumerInfo, stream *streamRead) (streamEnd uint64, judged *judgedEnd) {
	clk := s.client.ownClock()
	began := clk.Now()
	within, cancel := clk.WithTimeout(ctx, restartRecordWait)
	defer cancel()
	floor, past := ackFloor(info), false
	streamEnd = floor
	state, err := stream.wait(within)
	if err == nil {
		streamEnd = state.lastSeq
		state, past, err = s.pastStreamEnd(within, sessionID, state, max(floor, info.Delivered.Stream)+1)
	}
	if err == nil {
		position := consumerPosition(floor, info.Created)
		var last storedResumeRecord
		if !past {
			last, err = s.lastResumeRecord(within, sessionID)
		}
		s.awaitLossCheck(ctx, callsAfterARestartsRecord, restartRecordWait-clk.Now().Sub(began)-callsOfARestartsStore*stream.took)
		found := s.judge(state, past, floor+1, datedStart{floor + 1, info.Created})
		if judged = &found; found.lost {
			floor = found.start - 1
		}
		if err == nil && !past {
			err = s.storeRestartRecord(within, sessionID, SessionResumeRecord{Floor: floor, StreamID: state.id, Ends: position.ends, EndsAt: streamEnd, ConsumerCreated: recordTime(info.Created)}, last)
		}
	}
	if err != nil && ctx.Err() == nil {
		s.logger.Warn("a relay restart deletes the session's consumer without a record of its floor",
			slog.String("session_id", sessionID),
			slog.String("cause", string(cause)),
			slog.Uint64("floor", floor),
			slog.String("error", err.Error()))
	}
	return streamEnd, judged
}

func (s *SessionConsumers) storeRestartRecord(ctx context.Context, sessionID string, record SessionResumeRecord, last storedResumeRecord) error {
	for refused := false; ; refused = true {
		if last.StreamID == record.StreamID && (last.FromFirst || last.Floor <= record.Floor) {
			return nil
		}
		err := s.storeResumeRecord(ctx, sessionID, record, expectLastSubjectSequence(last.sequence))
		if refused || !preconditionLost(err) {
			return err
		}
		if last, err = s.lastResumeRecord(ctx, sessionID); err != nil {
			return err
		}
	}
}

func (s *SessionConsumers) leaving(ctx context.Context, leaves, most time.Duration) (context.Context, context.CancelFunc) {
	if deadline, ok := ctx.Deadline(); ok {
		most = min(most, deadline.Sub(s.client.ownClock().Now())-leaves)
	}
	return s.client.ownClock().WithTimeout(ctx, most)
}

func (s *SessionConsumers) lastRecordWithin(ctx context.Context, sessionID, streamID string) storedResumeRecord {
	ctx, cancel := s.client.ownClock().WithTimeout(ctx, lastRecordWait)
	defer cancel()
	var last storedResumeRecord
	err := ctx.Err()
	if err == nil {
		last, err = s.lastResumeRecord(ctx, sessionID)
	}
	if err != nil {
		s.logger.Warn("a session's last resume record could not be read, and the session's start or its floor is settled without it",
			slog.String("session_id", sessionID), slog.String("error", err.Error()))
	}
	if err != nil || last.StreamID != streamID {
		return storedResumeRecord{}
	}
	return last
}

func (s *SessionConsumers) lowerToRecords(ctx context.Context, sessionID string, start, first uint64, last storedResumeRecord, held *heldStart, leaves time.Duration) uint64 {
	switch {
	case start <= first:
		return start
	case last.FromFirst:
		return first
	case last.Ends == "":
		return start
	}
	ctx, cancel := s.leaving(ctx, leaves, recordWalkWait)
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
