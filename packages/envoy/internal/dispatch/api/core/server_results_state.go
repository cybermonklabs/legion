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
	ResultsReads           chan struct{}                                                   `json:"-" dispatch:"private"`
	ResultsReadsOnce       sync.Once                                                       `json:"-" dispatch:"private"`
	resultsLearningMu      sync.Mutex
	resultsLearning        map[string]chan struct{}
	ownResultsCalls        chan struct{}
	ownResultsCallsOnce    sync.Once
}

const resultsReadConcurrency = ciHeadReadConcurrency

const resultsComputationConcurrency = 8

const resultsReadCallCap = 32

const ResultsCallPoolSize = 64

func (s *Server) resultsCalls() chan struct{} {
	if s.Deps.ResultsCalls != nil {
		return s.Deps.ResultsCalls
	}
	s.ownResultsCallsOnce.Do(func() { s.ownResultsCalls = make(chan struct{}, ResultsCallPoolSize) })
	return s.ownResultsCalls
}

func (s *Server) WithResultsCalls(ctx context.Context) context.Context {
	return delivery.WithCallSlots(ctx, s.resultsCalls(), resultsReadCallCap)
}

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
		if s.ResultsLearningWait != nil {
			s.ResultsLearningWait(ctx, issue)
		}
		select {
		case <-learning:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (s *Server) storedHeadsReadOn(ctx context.Context, repo, sha string) context.Context {
	if s.StoredHeadsReadContext == nil {
		return ctx
	}
	return s.StoredHeadsReadContext(ctx, repo, sha)
}
