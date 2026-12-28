package bus

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
)

const (
	lossCheckWait   = time.Second
	lossRereadPause = 250 * time.Millisecond
	lossReadsAtOnce = 4
	lossLife        = 72 * time.Hour
	lossesMost      = 16
	pulledMost      = 64
	lossRestartsFor = 10 * time.Minute
)

var noLossCounts = time.Unix(math.MaxInt32<<8, 0)

type rememberedMessage struct {
	storedEnd
	unchecked bool
}

type streamLoss struct {
	at    time.Time
	first storedEnd
}

type streamLosses struct {
	checking chan struct{}

	mu       sync.Mutex
	streamID string
	read     uint64
	messages [1 + pulledMost]rememberedMessage
	pulled   int
	second   int64
	known    []streamLoss
	dropped  time.Time
	learned  func(first time.Time)
}

type recordTime struct{ time.Time }

func (t *recordTime) UnmarshalJSON(data []byte) error {
	if t.Time.UnmarshalJSON(data) != nil {
		t.Time = time.Time{}
	}
	return nil
}

type recordTimes []recordTime

func (t *recordTimes) UnmarshalJSON(data []byte) error {
	if json.Unmarshal(data, (*[]recordTime)(t)) != nil {
		*t = nil
	}
	return nil
}

// SetStreamLossObserver has learned called with the stored time of the first message after each loss
// of the stream's newest messages that this listener learns of soon after that message was stored.
func (s *SessionConsumers) SetStreamLossObserver(learned func(first time.Time)) {
	s.losses.mu.Lock()
	defer s.losses.mu.Unlock()
	s.losses.learned = learned
}

func (s *SessionConsumers) rememberPulled(seq uint64, stored time.Time) {
	l, second := &s.losses, s.client.ownClock().Now().Unix()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.pulled == 0 || l.second != second {
		l.pulled, l.second = l.pulled%pulledMost+1, second
	} else if stored.Before(l.messages[l.pulled].time) {
		return
	}
	l.messages[l.pulled] = rememberedMessage{storedEnd: storedEnd{seq: seq, time: stored}}
}

func (l *streamLosses) begin(read uint64, streamID string) (messages []rememberedMessage, current bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if read < l.read {
		return nil, false
	}
	l.read = read
	if l.streamID != streamID {
		l.streamID, l.messages, l.known, l.dropped = streamID, [1 + pulledMost]rememberedMessage{}, nil, time.Time{}
	}
	for i, message := range l.messages {
		if message.seq != 0 {
			messages = append(messages, message)
			l.messages[i].unchecked = true
		}
	}
	slices.SortFunc(messages, func(a, b rememberedMessage) int {
		if a.unchecked != b.unchecked {
			if a.unchecked {
				return -1
			}
			return 1
		}
		return b.time.Compare(a.time)
	})
	return messages, true
}

func (l *streamLosses) checked(message rememberedMessage) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i, held := range l.messages {
		if held.seq == message.seq && held.time.Equal(message.time) {
			l.messages[i] = rememberedMessage{}
		}
	}
}

func (s *SessionConsumers) checkLosses(ctx context.Context, read uint64, state sessionStreamState, lastAt time.Time) {
	ctx, cancel := clock.WithShownTimeout(s.client.ownClock(), ctx, lossCheckWait)
	defer cancel()
	l := &s.losses
	select {
	case l.checking <- struct{}{}:
		defer func() { <-l.checking }()
	case <-ctx.Done():
		return
	}
	messages, current := l.begin(read, state.id)
	if !current {
		return
	}
	var last StoredMessage
	var laneErr error
	var lane sync.WaitGroup
	lane.Go(func() { last, laneErr = s.client.lastStoredMessageOnce(ctx, SessionResumeSubjectPrefix+">") })
	s.checkRemembered(ctx, messages)
	lane.Wait()
	l.mu.Lock()
	if l.messages[0].seq == 0 {
		l.messages[0] = rememberedMessage{storedEnd: storedEnd{seq: state.lastSeq, time: lastAt}}
	}
	waiting := slices.DeleteFunc(slices.Clone(l.known), func(loss streamLoss) bool { return loss.first.seq != 0 })
	l.mu.Unlock()
	for _, loss := range waiting {
		_ = s.learnLoss(ctx, loss.at)
	}
	var record SessionResumeRecord
	if laneErr != nil || json.Unmarshal(last.Data, &record) != nil || record.StreamID != state.id {
		return
	}
	for _, at := range record.Losses {
		_ = s.learnLoss(ctx, at.Time)
	}
}

func (s *SessionConsumers) checkRemembered(ctx context.Context, messages []rememberedMessage) {
	for batch := range slices.Chunk(messages, lossReadsAtOnce) {
		var stored [lossReadsAtOnce]storedEnd
		var errs [lossReadsAtOnce]error
		var reads sync.WaitGroup
		for i, message := range batch {
			reads.Go(func() { stored[i], errs[i] = s.client.storedAt(ctx, message.seq) })
		}
		reads.Wait()
		for i, message := range batch {
			lost, err := errs[i] == nil && !stored[i].time.Equal(message.time), errs[i]
			if errors.Is(err, nats.ErrMsgNotFound) {
				lost, err = s.endedBelow(ctx, message.seq)
			}
			if err == nil && lost {
				err = s.learnLoss(ctx, message.time)
			}
			if err != nil {
				return
			}
			s.losses.checked(message)
			if lost {
				return
			}
		}
	}
}

func (s *SessionConsumers) endedBelow(ctx context.Context, seq uint64) (bool, error) {
	info, err := s.client.leaderStreamInfo(ctx, nil)
	if err != nil || info.State.LastSeq >= seq {
		return false, err
	}
	if err := s.client.ownClock().Sleep(ctx, lossRereadPause); err != nil {
		return false, err
	}
	info, err = s.client.leaderStreamInfo(ctx, nil)
	return err == nil && info.State.LastSeq < seq, err
}

func (s *SessionConsumers) learnLoss(ctx context.Context, at time.Time) error {
	l, now := &s.losses, s.client.ownClock().Now()
	l.mu.Lock()
	known := slices.IndexFunc(l.known, func(loss streamLoss) bool { return loss.at.Equal(at) })
	settled := known >= 0 && l.known[known].first.seq != 0 || !at.After(l.dropped) || now.Sub(at) >= lossLife
	l.mu.Unlock()
	if settled {
		return nil
	}
	first, err := s.client.firstStoredAfter(ctx, at)
	if err != nil && !errors.Is(err, nats.ErrMsgNotFound) {
		return err
	}
	l.mu.Lock()
	if known >= 0 {
		l.known[known].first = first
	} else {
		l.known = append(slices.DeleteFunc(l.known, func(loss streamLoss) bool { return now.Sub(loss.at) >= lossLife }), streamLoss{at: at, first: first})
		slices.SortFunc(l.known, func(a, b streamLoss) int { return a.at.Compare(b.at) })
		s.logger.Warn("the stream lost its newest messages", slog.Time("lost_message_stored_at", at), slog.Uint64("first_seq_after_loss", first.seq), slog.String("stream_id", l.streamID))
	}
	if len(l.known) > lossesMost {
		l.dropped = l.known[0].at
		l.known = slices.Delete(l.known, 0, 1)
		s.logger.Warn("the listener forgets the oldest of the stream's losses, since it keeps no more", slog.Time("lost_message_stored_at", l.dropped), slog.String("stream_id", l.streamID))
	}
	learned := l.learned
	l.mu.Unlock()
	if learned != nil && first.seq != 0 && now.Sub(first.time) <= lossRestartsFor {
		learned(first.time)
	}
	return nil
}

func (s *SessionConsumers) lossStart(read sessionStreamState, position uint64, created time.Time, seq uint64) (start uint64) {
	l, now := &s.losses, s.client.ownClock().Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.streamID != read.id {
		return 0
	}
	for _, loss := range l.known {
		first, older := loss.first.seq, created.Before(loss.first.time)
		if first == 0 {
			first, older = read.lastSeq+1, !created.After(loss.at)
		}
		if older && position > first && now.Sub(loss.at) < lossLife {
			start = min(cmp.Or(start, seq), first)
		}
	}
	return start
}

func (s *SessionConsumers) carriedLosses() recordTimes {
	l, now := &s.losses, s.client.ownClock().Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	var carried recordTimes
	for _, loss := range l.known {
		if now.Sub(loss.at) < lossLife {
			carried = append(carried, recordTime{loss.at.UTC()})
		}
	}
	return carried
}

type judgedEnd struct {
	seq, start uint64
	read       sessionStreamState
	past, lost bool
}

func (j judgedEnd) clamped() bool {
	return j.past && j.seq > j.read.lastSeq+1 && j.start == j.read.firstStart()
}

func (j *judgedEnd) lowerTo(other judgedEnd) bool {
	if !other.lost || other.start >= j.start && (j.lost || !j.past) {
		return false
	}
	j.start, j.lost = other.start, true
	return true
}

func (s *SessionConsumers) judge(read sessionStreamState, past bool, position, seq uint64, created time.Time) judgedEnd {
	judged := judgedEnd{seq: seq, start: seq, read: read, past: past}
	if start := s.lossStart(read, position, created, seq); start != 0 {
		judged.start, judged.lost = start, true
	} else if past && seq > read.lastSeq+1 {
		judged.start = read.firstStart()
	}
	return judged
}

func (s *SessionConsumers) logLoss(message, sessionID string, judged judgedEnd) {
	if !judged.lost || judged.clamped() {
		return
	}
	level := slog.LevelInfo
	if judged.past {
		level = slog.LevelWarn
	}
	s.logger.Log(context.Background(), level, message,
		slog.String("session_id", sessionID),
		slog.Uint64("asked_start", judged.seq),
		slog.Uint64("moved_start", judged.start),
		slog.Uint64("stream_last_seq", judged.read.lastSeq),
		slog.String("stream_id", judged.read.id))
}
