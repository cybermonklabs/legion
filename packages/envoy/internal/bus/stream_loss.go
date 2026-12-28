package bus

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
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
	rememberedMost  = 65
	lossRestartsFor = 10 * time.Minute

	callsAfterAKeep         = 13
	callsAfterAFreshStart   = 14
	callsAfterAFreshReplace = 10
)

var noLossCounts = time.Unix(1<<40, 0)

// streamLoss is one loss of the stream's newest messages: the stored times of the oldest and the newest
// message that it is known to have taken, and the first message left in the stream after them.
type streamLoss struct {
	from, at time.Time
	first    storedEnd
}

// reaches says that no message stored between the loss's own and at is left in the stream. A message
// stored at that time and lost has the same first message after it, so it went with the same loss.
func (l streamLoss) reaches(at time.Time) bool {
	return l.first.seq == 0 || at.Before(l.first.time)
}

type streamLosses struct {
	clock     clock.Clock
	checking  chan struct{}
	unchecked []storedEnd

	mu       sync.Mutex
	streamID string
	pulled   []storedEnd
	second   int64
	known    []streamLoss
	dropped  time.Time
	learned  func(first time.Time)
}

// SetStreamLossObserver has learned called with the stored time of the first message after each loss
// of the stream's newest messages that this listener learns of soon after that message was stored.
func (s *SessionConsumers) SetStreamLossObserver(learned func(first time.Time)) {
	s.losses.mu.Lock()
	defer s.losses.mu.Unlock()
	s.losses.learned = learned
}

func (s *SessionConsumers) rememberPulled(seq uint64, stored time.Time) {
	l, message, second := &s.losses, storedEnd{seq: seq, time: stored}, s.client.ownClock().Now().Unix()
	l.mu.Lock()
	defer l.mu.Unlock()
	if newest := len(l.pulled) - 1; newest > 0 && l.second == second {
		if !stored.Before(l.pulled[newest].time) {
			l.pulled[newest] = message
		}
		return
	}
	if len(l.pulled) == rememberedMost {
		l.pulled = slices.Delete(l.pulled, 1, 2)
	}
	l.pulled, l.second = append(l.pulled, message), second
}

func (l *streamLosses) take(streamID string, end storedEnd) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.streamID != "" && l.streamID != streamID {
		l.unchecked, l.pulled, l.known, l.dropped = nil, l.pulled[:0], nil, time.Time{}
	}
	l.streamID = streamID
	for _, message := range slices.Backward(l.pulled) {
		l.unchecked = append(l.unchecked, message)
	}
	if len(l.unchecked) > rememberedMost {
		slices.SortFunc(l.unchecked[1:], func(a, b storedEnd) int { return b.time.Compare(a.time) })
		l.unchecked = l.unchecked[:rememberedMost]
	}
	if l.pulled = l.pulled[:0]; end.seq > 0 {
		l.pulled = append(l.pulled, end)
	}
}

func (s *SessionConsumers) checkedState(ctx context.Context, read *streamRead, callsAfter int) (sessionStreamState, error) {
	state, err := read.wait(ctx)
	if err == nil {
		s.awaitLossCheck(ctx, read, callsAfter)
	}
	return state, err
}

func (s *SessionConsumers) awaitLossCheck(ctx context.Context, read *streamRead, callsAfter int) {
	ctx, cancel := s.leaving(ctx, time.Duration(callsAfter)*read.took, lossCheckWait)
	defer cancel()
	select {
	case <-read.checked:
	case <-ctx.Done():
	}
}

type readClockKey struct{}

func (c *Client) readClock(ctx context.Context) clock.Clock {
	if own, ok := ctx.Value(readClockKey{}).(clock.Clock); ok {
		return own
	}
	return c.ownClock()
}

func (s *SessionConsumers) checkLosses(streamID string, end storedEnd) {
	clk := cmp.Or(s.losses.clock, s.client.ownClock())
	ctx, cancel := clock.WithShownTimeout(clk, context.WithValue(context.Background(), readClockKey{}, clk), lossCheckWait)
	defer cancel()
	l := &s.losses
	select {
	case l.checking <- struct{}{}:
		defer func() { <-l.checking }()
	case <-ctx.Done():
		if end.seq > 0 {
			s.rememberPulled(end.seq, end.time)
		}
		return
	}
	l.take(streamID, end)
	var last StoredMessage
	var err error
	var lane sync.WaitGroup
	lane.Go(func() { last, err = s.client.lastStoredMessageOnce(ctx, SessionResumeSubjectPrefix+">") })
	firstErr := s.findFirst(ctx)
	if firstErr == nil {
		s.checkRemembered(ctx)
	}
	lane.Wait()
	var record SessionResumeRecord
	if firstErr != nil || err != nil || json.Unmarshal(last.Data, &record) != nil || record.StreamID != streamID {
		return
	}
	for _, at := range record.Losses {
		_ = s.learnLoss(ctx, timeOf(at))
	}
}

func (s *SessionConsumers) checkRemembered(ctx context.Context) {
	l := &s.losses
	for len(l.unchecked) > 0 {
		batch := l.unchecked[:min(lossReadsAtOnce, len(l.unchecked))]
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
			if l.unchecked = l.unchecked[1:]; lost {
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
	if err := s.client.readClock(ctx).Sleep(ctx, lossRereadPause); err != nil {
		return false, err
	}
	info, err = s.client.leaderStreamInfo(ctx, nil)
	return err == nil && info.State.LastSeq < seq, err
}

// findFirst asks for the first message after the newest loss while it has none. No other loss lacks
// one, since a loss with none reaches each later one. It comes before any loss is learned, since a
// message stored after the last check ends that reach.
func (s *SessionConsumers) findFirst(ctx context.Context) error {
	l := &s.losses
	newest := len(l.known) - 1
	if newest < 0 || l.known[newest].first.seq != 0 {
		return nil
	}
	first, err := s.client.firstStoredAfter(ctx, l.known[newest].at)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	l.mu.Lock()
	l.known[newest].first = first
	l.mu.Unlock()
	s.tellFirst(first)
	return nil
}

func (s *SessionConsumers) tellFirst(first storedEnd) {
	s.losses.mu.Lock()
	learned := s.losses.learned
	s.losses.mu.Unlock()
	if learned != nil && first.seq != 0 && s.client.ownClock().Now().Sub(first.time) <= lossRestartsFor {
		learned(first.time)
	}
}

// learnLoss adds the loss of a message stored at that time to the known ones, which stand in the order
// of their times. A message of a known loss only widens it: its newest time dates it and lives longest.
func (s *SessionConsumers) learnLoss(ctx context.Context, at time.Time) error {
	l, now := &s.losses, s.client.ownClock().Now()
	if at.Before(l.dropped) || now.Sub(at) >= lossLife {
		return nil
	}
	later := len(l.known)
	for later > 0 && l.known[later-1].from.After(at) {
		later--
	}
	if later > 0 && l.known[later-1].reaches(at) {
		if at.After(l.known[later-1].at) {
			l.mu.Lock()
			l.known[later-1].at = at
			l.mu.Unlock()
		}
		return nil
	}
	first, err := s.client.firstStoredAfter(ctx, at)
	if err != nil && !errors.Is(err, nats.ErrMsgNotFound) {
		return err
	}
	loss := streamLoss{from: at, at: at, first: first}
	if later < len(l.known) && loss.reaches(l.known[later].from) {
		l.mu.Lock()
		l.known[later].from = at
		l.mu.Unlock()
		return nil
	}
	l.mu.Lock()
	l.known = slices.DeleteFunc(slices.Insert(l.known, later, loss), func(loss streamLoss) bool { return now.Sub(loss.at) >= lossLife })
	oldest, forgets := l.known[0], len(l.known) > lossesMost
	if forgets {
		l.dropped = oldest.first.time
		l.known = slices.Delete(l.known, 0, 1)
	}
	l.mu.Unlock()
	s.logger.Warn("the stream lost its newest messages", slog.Time("lost_message_stored_at", at), slog.Uint64("first_seq_after_loss", first.seq), slog.String("stream_id", l.streamID))
	if forgets {
		s.logger.Warn("the listener forgets the oldest of the stream's losses, since it keeps no more", slog.Time("lost_message_stored_at", oldest.at), slog.String("stream_id", l.streamID))
	}
	s.tellFirst(first)
	return nil
}

func (s *SessionConsumers) carriedLosses() (carried []string) {
	l, now := &s.losses, s.client.ownClock().Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, loss := range l.known {
		if now.Sub(loss.at) < lossLife {
			carried = append(carried, recordTime(loss.at))
		}
	}
	return carried
}

type datedStart struct {
	seq     uint64
	created time.Time
}

type judgedEnd struct {
	seq, start uint64
	read       sessionStreamState
	past, lost bool
	created    time.Time
}

func (j judgedEnd) clamped() bool {
	return j.past && j.seq > j.read.lastSeq+1 && j.start == j.read.firstStart()
}

func (s *SessionConsumers) judge(read sessionStreamState, past bool, seq uint64, positions ...datedStart) judgedEnd {
	judged := judgedEnd{seq: seq, start: seq, read: read, past: past}
	if past && seq > read.lastSeq+1 {
		judged.start = read.firstStart()
	}
	l, now := &s.losses, s.client.ownClock().Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.streamID != read.id {
		return judged
	}
	for _, loss := range l.known {
		for _, position := range positions {
			first, older := loss.first.seq, position.created.Before(loss.first.time)
			if first == 0 {
				first, older = read.lastSeq+1, !position.created.After(loss.at)
			}
			if older && position.seq > first && now.Sub(loss.at) < lossLife && (!judged.lost || first < judged.start) {
				judged.start, judged.lost, judged.created = min(first, seq), true, position.created
			}
		}
	}
	return judged
}

func (s *SessionConsumers) logLoss(message, sessionID string, judged judgedEnd) {
	if !judged.lost || judged.clamped() || !judged.past && judged.start == judged.seq {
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
