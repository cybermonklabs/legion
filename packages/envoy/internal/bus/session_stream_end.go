package bus

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"maps"
	"time"
)

const (
	sessionEndQuiet = 2 * time.Minute
	sessionEndKept  = time.Hour
)

type endOf struct {
	sessionID string
	client    bool
}

type sessionEnd struct {
	end    OldEnd
	lost   bool
	handed uint64
}

type judgedStream struct {
	state  sessionStreamState
	lost   bool
	lowest uint64
}

func (j judgedStream) reached(start uint64) bool { return start <= j.lowest+1 }

// SettleEnd asks whether the stream lost messages that a standing consumer was past, and changes no
// consumer: again for one that a restart kept while NATS named an end of the stream before its
// position (SessionConsumerStart.Unsettled), and for one whose session registered while its relay
// ran. handed is the last message that the consumer handed out since the restart. A later one than
// before starts the quiet time again, and proves nothing: a stream that lost messages can have grown
// past the position. lost says that the stream lost messages, so that the session's next restart
// creates the consumer again; with neither value set, the end covers the position.
func (s *SessionConsumers) SettleEnd(ctx context.Context, sessionID string, start SessionConsumerStart, handed uint64) (lost, unsettled bool, err error) {
	state, err := s.streamState(ctx)
	if err != nil {
		return false, true, err
	}
	judged, err := s.judgeEnd(ctx, endOf{sessionID: sessionID}, state, StreamPlace{Start: start.StartSeq, Handed: max(start.AckFloor, start.PriorDelivered, handed)})
	if errors.Is(err, ErrOldStreamEnd) {
		return false, true, nil
	}
	return judged.lost, err != nil, err
}

// LostClientPosition reports whether the stream lost the message at seq, the last one that sessionID's
// client says it handled, or is another stream than streamID now. While NATS names an end of the
// stream before seq and nothing tells an old answer from a loss, it answers false. What it remembers
// of seq decides nothing about the session's consumer, whose position can be another one.
func (s *SessionConsumers) LostClientPosition(ctx context.Context, sessionID, streamID string, seq uint64) (bool, error) {
	state, err := s.streamState(ctx)
	if err != nil {
		return false, err
	}
	if state.id != streamID {
		return true, nil
	}
	of := endOf{sessionID: sessionID, client: true}
	if known := s.knownEnd(of); seq < known.end.place.Handed || known.lost && seq != known.end.place.Handed {
		s.forgetEnd(of)
	}
	judged, err := s.judgeEnd(ctx, of, state, StreamPlace{Start: seq + 1, Handed: seq})
	if errors.Is(err, ErrOldStreamEnd) {
		return false, nil
	}
	return judged.lost, err
}

func (s *SessionConsumers) pastStreamEnd(ctx context.Context, sessionID string, read sessionStreamState, seq uint64) (sessionStreamState, bool, error) {
	seq = max(seq, 1)
	judged, err := s.judgeEnd(ctx, endOf{sessionID: sessionID}, read, StreamPlace{Start: seq, Handed: seq - 1})
	if errors.Is(err, ErrOldStreamEnd) && judged.reached(seq) {
		err = nil
	}
	return judged.state, judged.lost && !judged.reached(seq), err
}

func (s *SessionConsumers) judgeEnd(ctx context.Context, of endOf, read sessionStreamState, place StreamPlace) (judgedStream, error) {
	known := s.knownEnd(of)
	if known.lost {
		return judgedStream{state: read, lost: true, lowest: known.end.lowest}, nil
	}
	if known.end.Unsettled() {
		if place.Handed > known.handed {
			known.handed, known.end.moved = place.Handed, read.at
		}
		judged, err := s.askEnd(ctx, of, known, known.end.place, read)
		if err != nil || judged.lost || place.Handed <= read.lastSeq {
			return judged, err
		}
	}
	if place.Handed > read.lastSeq {
		var err error
		if read, err = s.rereadEnd(ctx, of.sessionID, read, place.Handed); err != nil {
			return judgedStream{}, err
		}
	}
	if place.Handed <= read.lastSeq {
		return judgedStream{state: read, lowest: read.lastSeq}, nil
	}
	return s.askEnd(ctx, of, sessionEnd{end: OldEnd{Quiet: sessionEndQuiet}, handed: place.Handed}, place, read)
}

func (s *SessionConsumers) askEnd(ctx context.Context, of endOf, was sessionEnd, place StreamPlace, read sessionStreamState) (judgedStream, error) {
	known := was
	_, lost, err := known.end.StartAt(ctx, place, read.answer(), s.storedAt(read.stored))
	old := errors.Is(err, ErrOldStreamEnd)
	if err != nil && !old {
		return judgedStream{}, err
	}
	known.lost = lost
	s.rememberEnd(of, was, known, read.at)
	switch {
	case old && !was.end.Unsettled():
		line := "NATS names an end of the stream before a session consumer's position; the consumer stays, and none is created, until it is known whether the stream lost messages"
		if of.client {
			line = "NATS names an end of the stream before the position of a session's client; the client is told of no missing messages until it is known whether the stream lost any"
		}
		s.logger.Warn(line, slog.String("session_id", of.sessionID), slog.Uint64("position", place.Handed), slog.Uint64("stream_last_seq", read.lastSeq),
			slog.Time("answered_at", read.at), slog.String("stream_id", read.id))
	case !old && !lost:
		s.logger.Info("the stream's end covers the session's position again",
			slog.String("session_id", of.sessionID), slog.Bool("client", of.client), slog.Uint64("position", place.Handed), slog.Uint64("stream_last_seq", read.lastSeq))
		return judgedStream{state: read, lowest: read.lastSeq}, nil
	}
	return judgedStream{state: read, lost: lost, lowest: known.end.lowest}, err
}

func (s *SessionConsumers) knownEnd(of endOf) sessionEnd {
	s.endsMu.Lock()
	defer s.endsMu.Unlock()
	return s.ends[of]
}

func (s *SessionConsumers) unsettledEnd(sessionID string) bool {
	known := s.knownEnd(endOf{sessionID: sessionID})
	return known.end.Unsettled()
}

func (s *SessionConsumers) rememberEnd(of endOf, was, known sessionEnd, now time.Time) {
	s.endsMu.Lock()
	defer s.endsMu.Unlock()
	if !s.ends[of].end.answered.Equal(was.end.answered) {
		return
	}
	maps.DeleteFunc(s.ends, func(_ endOf, end sessionEnd) bool { return now.Sub(end.end.answered) > sessionEndKept })
	if !known.end.Unsettled() {
		delete(s.ends, of)
		return
	}
	if s.ends == nil {
		s.ends = map[endOf]sessionEnd{}
	}
	s.ends[of] = known
}

func (s *SessionConsumers) forgetEnd(of endOf) {
	s.endsMu.Lock()
	defer s.endsMu.Unlock()
	delete(s.ends, of)
}

func (s *SessionConsumers) rereadEnd(ctx context.Context, sessionID string, read sessionStreamState, handed uint64) (sessionStreamState, error) {
	clk := s.client.ownClock()
	began := clk.Now()
	end := began.Add(s.pastEndWaitWithin(ctx))
	pause := pastEndRereadFirst
	for {
		newer, err := s.streamState(ctx)
		if err != nil {
			return sessionStreamState{}, err
		}
		if handed <= newer.lastSeq {
			s.logger.Info("session consumer position past one stream read, caught up by a later read",
				slog.String("session_id", sessionID),
				slog.Uint64("position", handed+1),
				slog.Uint64("stream_last_seq", read.lastSeq),
				slog.Uint64("caught_up_last_seq", newer.lastSeq),
				slog.Int64("waited_ms", clk.Now().Sub(began).Milliseconds()))
			return newer, nil
		}
		left := end.Sub(clk.Now())
		if left <= 0 {
			return newer, nil
		}
		if err := clk.Sleep(ctx, min(pause, left)); err != nil {
			return sessionStreamState{}, namedOn(ctx, s.client.Connection(), err)
		}
		pause = min(2*pause, pastEndRereadMost)
	}
}

func (s *SessionConsumers) pastEndWaitWithin(ctx context.Context) time.Duration {
	wait := cmp.Or(s.pastEndWait, pastEndWait)
	if deadline, ok := ctx.Deadline(); ok {
		wait = min(wait, time.Until(deadline)/2)
	}
	return wait
}
