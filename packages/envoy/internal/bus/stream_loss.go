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
	lossCheckWait      = time.Second
	lossReadWait       = 5 * time.Second
	lossRereadPause    = 250 * time.Millisecond
	lossLife           = 72 * time.Hour
	lossesMost         = 16
	rememberedMost     = 65
	lossUnreadLogEvery = time.Minute
	lossRestartsFor    = 10 * time.Minute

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
	clock    clock.Clock
	learning chan struct{}

	mu            sync.Mutex
	streamID      string
	pulled        []storedEnd
	second        int64
	unread        []storedEnd
	walk          chan struct{}
	skipped       int
	skippedLogged time.Time
	knownOf       string
	known         []streamLoss
	dropped       time.Time
	learned       func(first time.Time)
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
		l.skipped++
	}
	l.pulled, l.second = append(l.pulled, message), second
}

// take hands the messages remembered since the last read of the stream to the walk, and answers how many
// were dropped unread and are to be logged now.
func (l *streamLosses) take(streamID string, end storedEnd, now time.Time) (skipped int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.streamID != "" && l.streamID != streamID {
		l.unread, l.pulled, l.skipped = nil, l.pulled[:0], 0
	}
	l.streamID = streamID
	l.unread = append(l.unread, l.pulled...)
	slices.SortFunc(l.unread, func(a, b storedEnd) int { return b.time.Compare(a.time) })
	if over := len(l.unread) - rememberedMost; over > 0 {
		l.unread, l.skipped = l.unread[:rememberedMost], l.skipped+over
	}
	if l.pulled = l.pulled[:0]; end.seq > 0 {
		l.pulled = append(l.pulled, end)
	}
	if l.skipped > 0 && now.Sub(l.skippedLogged) >= lossUnreadLogEvery {
		skipped, l.skipped, l.skippedLogged = l.skipped, 0, now
	}
	return skipped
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

func (s *SessionConsumers) lossReadsWithin(wait time.Duration) (context.Context, context.CancelFunc) {
	clk := cmp.Or(s.losses.clock, s.client.ownClock())
	return clock.WithShownTimeout(clk, context.WithValue(context.Background(), readClockKey{}, clk), wait)
}

func (s *SessionConsumers) checkLosses(streamID string, end storedEnd) {
	ctx, cancel := s.lossReadsWithin(lossCheckWait)
	defer cancel()
	if skipped := s.losses.take(streamID, end, s.client.ownClock().Now()); skipped > 0 {
		s.logger.Warn("the listener dropped messages that it had no time to read again, so it misses a loss that only they show",
			slog.Int("messages", skipped), slog.String("stream_id", streamID))
	}
	s.learnFromLane(ctx, streamID)
	select {
	case <-s.joinWalk():
	case <-ctx.Done():
	}
}

func (s *SessionConsumers) learnFromLane(ctx context.Context, streamID string) {
	var record SessionResumeRecord
	var lost []time.Time
	last, err := s.client.lastStoredMessageOnce(ctx, SessionResumeSubjectPrefix+">")
	if err == nil && json.Unmarshal(last.Data, &record) == nil && record.StreamID == streamID {
		for _, at := range record.Losses {
			lost = append(lost, timeOf(at))
		}
	}
	_ = s.learn(ctx, streamID, lost...)
}

// joinWalk starts a walk where none runs. The channel closes when the walk finds a loss, or ends.
func (s *SessionConsumers) joinWalk() <-chan struct{} {
	l := &s.losses
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.walk == nil {
		l.walk = make(chan struct{})
		go s.walkUnread()
	}
	return l.walk
}

// walkUnread reads the remembered messages again, the newest first, until none is left or a read gets no
// answer. It reads one at a time: nats-server lets no write into the stream while a read of a stored
// message loads its block, and reads beside each other hold a write up for longer.
func (s *SessionConsumers) walkUnread() {
	l := &s.losses
	l.mu.Lock()
	defer l.mu.Unlock()
	for len(l.unread) > 0 {
		streamID, message := l.streamID, l.unread[0]
		l.mu.Unlock()
		lost, err := s.checkRemembered(streamID, message)
		l.mu.Lock()
		if err != nil {
			break
		}
		if i := slices.Index(l.unread, message); i >= 0 {
			l.unread = slices.Delete(l.unread, i, i+1)
		}
		if lost {
			close(l.walk)
			l.walk = make(chan struct{})
		}
	}
	close(l.walk)
	l.walk = nil
}

func (s *SessionConsumers) checkRemembered(streamID string, message storedEnd) (lost bool, err error) {
	ctx, cancel := s.lossReadsWithin(lossReadWait)
	defer cancel()
	stored, err := s.client.storedAt(ctx, message.seq)
	gone := errors.Is(err, nats.ErrMsgNotFound)
	if err != nil && !gone || err == nil && stored.time.Equal(message.time) {
		return false, err
	}
	ctx, cancelConfirm := s.lossReadsWithin(lossReadWait)
	defer cancelConfirm()
	if gone {
		if lost, err := s.endedBelow(ctx, message.seq); !lost {
			return false, err
		}
	}
	return true, s.learn(ctx, streamID, message.time)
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

// learn adds the losses of the messages stored at those times. The walk and a read of the lane can both
// learn, and each builds on the losses known so far, so they take turns, and only a learner changes them.
func (s *SessionConsumers) learn(ctx context.Context, streamID string, lost ...time.Time) error {
	l := &s.losses
	select {
	case l.learning <- struct{}{}:
		defer func() { <-l.learning }()
	case <-ctx.Done():
		return ctx.Err()
	}
	l.mu.Lock()
	past := l.streamID != streamID
	if !past && l.knownOf != streamID {
		l.knownOf, l.known, l.dropped = streamID, nil, time.Time{}
	}
	l.mu.Unlock()
	if past {
		return nil
	}
	if err := s.findFirst(ctx); err != nil {
		return err
	}
	for _, at := range lost {
		if err := s.learnLoss(ctx, at); err != nil {
			return err
		}
	}
	return nil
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
	s.logger.Warn("the stream lost its newest messages", slog.Time("lost_message_stored_at", at), slog.Uint64("first_seq_after_loss", first.seq), slog.String("stream_id", l.knownOf))
	if forgets {
		s.logger.Warn("the listener forgets the oldest of the stream's losses, since it keeps no more", slog.Time("lost_message_stored_at", oldest.at), slog.String("stream_id", l.knownOf))
	}
	s.tellFirst(first)
	return nil
}

func (s *SessionConsumers) carriedLosses() (carried []string) {
	l, now := &s.losses, s.client.ownClock().Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, loss := range l.known {
		if l.knownOf == l.streamID && now.Sub(loss.at) < lossLife {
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
	if l.knownOf != read.id {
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
