package core

import (
	"context"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/metrics"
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
	ResultsReads        chan struct{}                                                   `json:"-" dispatch:"private"`
	ResultsReadsOnce    sync.Once                                                       `json:"-" dispatch:"private"`
	resultsLearningMu   sync.Mutex
	resultsLearning     map[string]chan struct{}
}

const resultsReadConcurrency = ciHeadReadConcurrency

const resultsComputationConcurrency = 8

func (s *Server) TakeResultsRead(ctx context.Context) error {
	s.ResultsReadsOnce.Do(func() {
		s.ResultsReads = make(chan struct{}, resultsComputationConcurrency)
	})
	select {
	case s.ResultsReads <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-s.ResultsReads
			return err
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// The commit-pull prefetch runs before discoveries are stored. Let the next writer
// of this issue start with the stored answers, without sharing a reader or a response.
func (s *Server) takeResultsLearning(ctx context.Context, issue string) (func(), error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		s.resultsLearningMu.Lock()
		learning := s.resultsLearning[issue]
		if learning == nil {
			if s.resultsLearning == nil {
				s.resultsLearning = make(map[string]chan struct{})
			}
			done := make(chan struct{})
			s.resultsLearning[issue] = done
			s.resultsLearningMu.Unlock()
			return sync.OnceFunc(func() {
				s.resultsLearningMu.Lock()
				delete(s.resultsLearning, issue)
				close(done)
				s.resultsLearningMu.Unlock()
			}), nil
		}
		s.resultsLearningMu.Unlock()
		s.Hooks.beforeResultsLearningWait(ctx, issue)
		select {
		case <-learning:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}
