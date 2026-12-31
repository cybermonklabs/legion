package core

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/metrics"
)

type ServerResultsState struct {
	SpecReads              specresults.Reads                                               `json:"-" dispatch:"private"`
	ResultRolesNamed       *metrics.Counter                                                `json:"-" dispatch:"private"`
	ProcessLiveWindow      time.Duration                                                   `json:"-" dispatch:"private"`
	ResultsClock           func() time.Time                                                `json:"-" dispatch:"private"`
	CiReadHold             func(ctx context.Context) (context.Context, context.CancelFunc) `json:"-" dispatch:"private"`
	ResultsPrefetched      func()                                                          `json:"-" dispatch:"private"`
	ResultsReadingThrough  func(ctx context.Context, repo, sha string)                     `json:"-" dispatch:"private"`
	ResultsClaiming        func(ctx context.Context, repo, sha string)                     `json:"-" dispatch:"private"`
	ResultsClaimed         func(ctx context.Context, repo, sha string)                     `json:"-" dispatch:"private"`
	ResultsStored          func(ctx context.Context, repo, sha string)                     `json:"-" dispatch:"private"`
	StoredHeadsReadContext func(ctx context.Context, repo, sha string) context.Context     `json:"-" dispatch:"private"`
	ResultsLearningWait    func(ctx context.Context, issue string)                         `json:"-" dispatch:"private"`
	Branches               delivery.Branches                                               `json:"-" dispatch:"private"`
	CommitPulls            delivery.CommitPullReads                                        `json:"-" dispatch:"private"`
	CheckStatesSchedule    CheckStatesSchedule                                             `json:"-" dispatch:"private"`
	CheckStatesHooks       CheckStatesHooks                                                `json:"-" dispatch:"private"`
	resultsReads           resultsReadLimit
	checkReads             resultsReadLimit
	resultsLearningMu      sync.Mutex
	resultsLearning        map[string]chan struct{}
}

const resultsReadConcurrency = ciHeadReadConcurrency

const resultsComputationConcurrency = 8

type resultsReadLimit struct {
	once    sync.Once
	slots   chan struct{}
	waiting atomic.Pointer[func(context.Context)]
}

func (s *Server) TakeResultsRead(ctx context.Context) (func(), error) {
	return s.resultsReads.take(ctx)
}

func (l *resultsReadLimit) take(ctx context.Context) (func(), error) {
	l.once.Do(func() {
		l.slots = make(chan struct{}, resultsComputationConcurrency)
	})
	release := func() { <-l.slots }
	if observe := l.waiting.Load(); observe != nil && len(l.slots) == cap(l.slots) {
		(*observe)(ctx)
	}
	select {
	case l.slots <- struct{}{}:
		if err := ctx.Err(); err != nil {
			release()
			return nil, err
		}
		return release, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Serialize discovery for this issue so the next writer can use the stored answers.
func (s *Server) takeResultsReadForWriter(ctx context.Context, issue string, limit *resultsReadLimit) (func(), func(), error) {
	for {
		release, err := limit.take(ctx)
		if err != nil {
			return nil, nil, err
		}
		s.resultsLearningMu.Lock()
		if err := ctx.Err(); err != nil {
			s.resultsLearningMu.Unlock()
			release()
			return nil, nil, err
		}
		learning := s.resultsLearning[issue]
		if learning == nil {
			if s.resultsLearning == nil {
				s.resultsLearning = make(map[string]chan struct{})
			}
			done := make(chan struct{})
			s.resultsLearning[issue] = done
			s.resultsLearningMu.Unlock()
			return release, sync.OnceFunc(func() {
				s.resultsLearningMu.Lock()
				delete(s.resultsLearning, issue)
				close(done)
				s.resultsLearningMu.Unlock()
			}), nil
		}
		s.resultsLearningMu.Unlock()
		// Return the slot before waiting for this issue to finish discovery.
		release()
		if s.ResultsLearningWait != nil {
			s.ResultsLearningWait(ctx, issue)
		}
		select {
		case <-learning:
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
	}
}

func (s *Server) storedHeadsReadOn(ctx context.Context, repo, sha string) context.Context {
	if s.StoredHeadsReadContext == nil {
		return ctx
	}
	return s.StoredHeadsReadContext(ctx, repo, sha)
}
