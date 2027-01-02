package stores

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
)

const askAgain = time.Second

type silence struct {
	heard time.Time
	since time.Time
	told  bool
}

func (p *Places) hears(stream string) {
	p.snapshotMu.Lock()
	defer p.snapshotMu.Unlock()
	p.snapshotsFor(stream).silence.heard = time.Now()
}

func (p *Places) leaderAnswers(stream string) {
	now := time.Now()
	p.snapshotMu.Lock()
	of := &p.snapshotsFor(stream).silence
	was := *of
	*of = silence{heard: now}
	p.snapshotMu.Unlock()
	if was.told && p.Log != nil {
		p.Log.Info("catch-up gets answers from a store again", "store", stream, "silent_for", now.Sub(was.since).Round(time.Millisecond).String())
	}
}

func (p *Places) hearsNothing(stream string, asked time.Time, tells bool) {
	p.snapshotMu.Lock()
	of := &p.snapshotsFor(stream).silence
	if of.since.IsZero() && !of.heard.After(asked) {
		of.since = asked
	}
	tells = tells && !of.since.IsZero() && !of.told
	of.told = of.told || tells
	p.snapshotMu.Unlock()
	if tells && p.Log != nil {
		p.Log.Warn("catch-up gets no answer from a store", "store", stream)
	}
}

func (p *Places) isSilent(stream string) bool {
	p.snapshotMu.Lock()
	defer p.snapshotMu.Unlock()
	return !p.snapshotsFor(stream).silence.since.IsZero()
}

// NotesWait has MetSilence say so where a wait of the store's call that began then has lasted more than a second. Each
// request of the store tells of its own wait.
func (s *Store) NotesWait(began time.Time) {
	if time.Since(began) > askAgain {
		s.metSilence.Store(true)
	}
}

func (s *Store) readStored(ctx context.Context, conn *nats.Conn, stream, subject string, data []byte) (*nats.Msg, error) {
	type answer struct {
		reply *nats.Msg
		err   error
	}
	open, end := context.WithCancel(ctx)
	defer end()
	answers := make(chan answer, 1)
	ended := func(err error) (*nats.Msg, error) {
		select {
		case got := <-answers:
			return got.reply, got.err
		default:
			return nil, err
		}
	}
	mayAskState := stream != cievidence.CopiesStream
	takes := func(again bool) (*heldPlace, error) {
		for asksState := mayAskState && (again || s.places.isSilent(stream)); ; asksState = true {
			if asksState {
				if _, err := s.afterInfo(open, stream); err != nil && open.Err() != nil {
					return nil, err
				}
			}
			place, err := s.places.hold(open, s.kind, again || s.kind == Mail)
			if err != nil || asksState || !mayAskState || !s.places.isSilent(stream) {
				return place, err
			}
			place.release()
		}
	}
	for wait, again := askAgain, false; ; wait, again = 2*wait, true {
		place, err := takes(again)
		if err != nil {
			return ended(err)
		}
		var heard atomic.Bool
		asked := time.Now()
		question, giveUp := context.WithCancel(open)
		go func() {
			defer giveUp()
			reply, err := s.asksOf(question).Request(question, "STREAM.MSG.GET", func(ctx context.Context) (*nats.Msg, error) {
				reply, err := bus.RequestConfirmedOnConn(ctx, conn, subject, data)
				if err == nil {
					heard.Store(true)
					s.places.hears(stream)
				}
				return reply, err
			})
			if err == nil {
				s.places.leaderAnswers(stream)
			}
			if held := place.release(); !held && err != nil {
				return
			}
			select {
			case answers <- answer{reply, err}:
			default:
			}
			end()
		}()
		quiet := time.NewTimer(wait)
		select {
		case <-open.Done():
			quiet.Stop()
			return ended(open.Err())
		case <-quiet.C:
		}
		if heard.Load() {
			<-open.Done()
			return ended(open.Err())
		}
		s.places.hearsNothing(stream, asked, false)
		place.leave(giveUp)
	}
}
