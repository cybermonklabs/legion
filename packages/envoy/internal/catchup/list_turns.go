package catchup

import (
	"context"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	signInsAtOnce = 256
	changesAtOnce = 256
)

type pool struct {
	places chan struct{}
	newest *newestFirst
	wait   time.Duration
	crowds bool
	calls  int
	bytes  int

	mu        sync.Mutex
	held      int
	heldBytes int
}

func newSignIns(atOnce, calls, bytes int) *pool {
	return &pool{newest: &newestFirst{atOnce: atOnce}, wait: lists.SignInWait, crowds: true, calls: calls, bytes: bytes}
}

func newChanges(atOnce, calls, bytes int) *pool {
	return &pool{places: make(chan struct{}, atOnce), wait: placeTimeout, calls: calls, bytes: bytes}
}

func newTurns(atOnce int) *pool {
	return &pool{places: make(chan struct{}, atOnce), calls: requestsAtOnce, bytes: pendingBytes}
}

func newFewCalls(atOnce int) *pool {
	return &pool{places: make(chan struct{}, atOnce), calls: requestsAtOnce / 32, bytes: pendingBytes / 32}
}

func (p *pool) enter(bytes int) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.held == p.calls || p.heldBytes+bytes > p.bytes {
		return false
	}
	p.held++
	p.heldBytes += bytes
	return true
}

func (p *pool) leave(bytes int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.held--
	p.heldBytes -= bytes
}

func (p *pool) take(waiting context.Context) (release func(), err error) {
	if p.newest != nil {
		if !p.newest.take(waiting) {
			return nil, p.refuses(waiting.Err())
		}
		return p.newest.release, nil
	}
	release = func() { <-p.places }
	select {
	case p.places <- struct{}{}:
		return release, nil
	default:
	}
	select {
	case p.places <- struct{}{}:
		return release, nil
	case <-waiting.Done():
		return nil, p.refuses(waiting.Err())
	}
}

func (p *pool) refuses(err error) error {
	return &lists.TryAgain{Why: "others of its kind were first", Err: err, Crowded: p.crowds}
}

type readList struct {
	request native.SessionListRequest
	unread  error
	noRoom  error
}

func (s *Service) takeList(p *logins, msg *nats.Msg) {
	ctx, cancel := clock.WithShownTimeout(s.clock, context.Background(), callLimit)
	s.countDroppedCalls(p, msg.Sub)
	var list readList
	list.request, list.unread = native.DecodeSessionListRequest(msg.Data)
	size := msg.Size()
	msg.Data = nil
	turns, waiting, stop := s.changes, ctx, cancel
	if list.request.Start {
		turns = s.signIns
		waiting, stop = s.clock.WithTimeout(ctx, turns.wait)
	}
	serve := func() {
		defer cancel()
		defer stop()
		s.series.countCall(native.SessionCallVerbList, s.serveList(ctx, waiting, p, msg, list))
	}
	if list.unread != nil {
		serve()
		return
	}
	if !turns.enter(size) {
		list.noRoom = turns.refuses(nil)
		serve()
		return
	}
	p.underWay.Go(func() {
		defer turns.leave(size)
		serve()
	})
}

func (s *Service) signInTurn(waiting context.Context, p *logins, session string) (done func(), err error) {
	release, err := s.signIns.take(waiting)
	if err != nil {
		return nil, err
	}
	awaitGroup, err := unlessEnded(waiting, func() (func(context.Context) error, error) {
		return s.calls.Queue(waiting, p.conns(), session)
	}, nil)
	if err != nil {
		release()
		if waiting.Err() != nil {
			err = s.signIns.refuses(err)
		}
		return nil, err
	}
	if awaitGroup == nil {
		return release, nil
	}
	release()
	if err := awaitGroup(waiting); err != nil {
		return nil, err
	}
	return s.signIns.take(waiting)
}

func (s *Service) changeTurn(ctx context.Context) (done func(), err error) {
	waiting, stop := s.clock.WithTimeout(ctx, s.changes.wait)
	defer stop()
	return s.changes.take(waiting)
}

func (s *Service) endOnce(ctx context.Context, session, list string, end func() (native.SessionListResult, error)) (native.SessionListResult, error) {
	ended, err, _ := s.ends.Do(session+"."+list, func() (any, error) {
		done, err := s.changeTurn(ctx)
		if err != nil {
			return nil, err
		}
		defer done()
		return unlessEnded(ctx, end, nil)
	})
	result, _ := ended.(native.SessionListResult)
	return result, err
}
