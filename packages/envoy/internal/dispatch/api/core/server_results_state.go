package core

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/specresults"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

type ServerResultsState struct {
	SpecReads           specresults.Reads                                               `json:"-" dispatch:"private"`
	ResultRolesNamed    *metrics.Counter                                                `json:"-" dispatch:"private"`
	ProcessLiveWindow   time.Duration                                                   `json:"-" dispatch:"private"`
	ResultsClock        func() time.Time                                                `json:"-" dispatch:"private"`
	CiReadHold          func(ctx context.Context) (context.Context, context.CancelFunc) `json:"-" dispatch:"private"`
	Branches            delivery.Branches                                               `json:"-" dispatch:"private"`
	CommitPulls         delivery.CommitPullReads                                        `json:"-" dispatch:"private"`
	CheckStatesSchedule CheckStatesSchedule                                             `json:"-" dispatch:"private"`
	CheckStatesHooks    CheckStatesHooks                                                `json:"-" dispatch:"private"`
	ResultsReads        resultsReadLimit                                                `json:"-" dispatch:"private"`
	CheckReads          resultsReadLimit                                                `json:"-" dispatch:"private"`
	resultsLearningMu   sync.Mutex
	resultsLearning     map[string]chan struct{}
}

const resultsComputationConcurrency = 8

type resultsReadLimit struct {
	once    sync.Once
	slots   chan struct{}
	waiting atomic.Pointer[func(context.Context)]
}

func (l *resultsReadLimit) Take(ctx context.Context) (func(), error) {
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
func (s *Server) TakeResultsReadForWriter(ctx context.Context, issue string, limit *resultsReadLimit) (func(), func(), error) {
	for {
		release, err := limit.Take(ctx)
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
		s.Hooks.beforeResultsLearningWait(ctx, issue)
		select {
		case <-learning:
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
	}
}
