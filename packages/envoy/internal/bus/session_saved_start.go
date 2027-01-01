package bus

import (
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// savedStart is where this listener planned the next consumer of a session, with the stream that it was planned for.
// Where seq is 0 it holds handed or owed alone, and is no start. otherStream says that the stream is newer than the
// consumer that seq was read from, and left that the session has gone on at another listener since. owed is the time of a
// gap that the next consumer has to bear.
type savedStart struct {
	stream      string
	otherStream bool
	seq         uint64
	pastEnd     bool
	left        bool
	owed        time.Time
	handed      handedOut
}

// places reports whether seq is a position in stream.
func (start savedStart) places(stream sessionStreamState) bool {
	if start.otherStream || start.pastEnd {
		return false
	}
	return start.stream == "" || stream.id == "" || start.stream == stream.id
}

type startVerdict uint8

const (
	startStands startVerdict = iota
	startTellsGap
	startFromFirst
)

// judgeStart says what a restart makes of the consumer that it found, against the start that was saved before. It judges
// only where nothing else makes the restart create the consumer again.
func judgeStart(saved *savedStart, found *jetstream.ConsumerInfo, stream sessionStreamState) startVerdict {
	begins := found.Config.OptStartSeq
	switch {
	case saved == nil || saved.left:
		return startStands
	case saved.places(stream):
		if begins > saved.seq {
			return startTellsGap
		}
		return startStands
	case begins <= stream.firstStart():
		return startTellsGap
	}
	return startFromFirst
}

type missingFinding struct {
	saved   *savedStart
	record  *SessionResumeRecord
	asked   uint64
	earlier *EarlierConsumer
	last    string
	stream  sessionStreamState
}

// EarlierConsumer is the consumer that a session's entry names. Made is zero where the entry was written before the
// consumer's create was answered.
type EarlierConsumer struct {
	Made time.Time
}

func (f missingFinding) lastOnAnotherStream() bool {
	if f.earlier != nil && !f.earlier.Made.IsZero() {
		return f.earlier.Made.Before(f.stream.created)
	}
	return f.last != "" && f.stream.id != "" && f.last != f.stream.id
}

// judgeMissing says where the next consumer of a session starts that has none, and whether the session has to hear of a
// gap. A start of 0 leaves the place to the create itself (planCreate).
func judgeMissing(f missingFinding) (start uint64, gap bool) {
	switch {
	case f.saved != nil && f.saved.left && f.record != nil:
		start = f.record.Floor + 1
		if f.saved.places(f.stream) {
			start = max(start, f.saved.seq)
		}
		return start, false
	case f.saved != nil && f.saved.places(f.stream):
		return f.saved.seq, false
	case f.saved != nil:
		return f.stream.firstStart(), true
	case f.record != nil || f.asked > 0:
		return 0, false
	case f.lastOnAnotherStream():
		return f.stream.firstStart(), true
	}
	return 0, f.earlier != nil
}

func (s *SessionConsumers) savedStart(sessionID string) (savedStart, bool) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	start := s.saved[sessionID]
	return start, start.seq > 0
}

func (s *SessionConsumers) saveStart(sessionID string, start savedStart) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	s.saveStartLocked(sessionID, start)
}

func (s *SessionConsumers) saveStartLocked(sessionID string, start savedStart) {
	if start.seq == 0 && start.owed.IsZero() && start.handed == (handedOut{}) {
		delete(s.saved, sessionID)
		return
	}
	if s.saved == nil {
		s.saved = map[string]savedStart{}
	}
	s.saved[sessionID] = start
}

func (s *SessionConsumers) handedOutOf(sessionID string) handedOut {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	return s.saved[sessionID].handed
}

func (s *SessionConsumers) setHandedOut(sessionID string, handed handedOut) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	start := s.saved[sessionID]
	start.handed = handed
	s.saveStartLocked(sessionID, start)
}
