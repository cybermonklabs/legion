package core

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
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
	Branches               delivery.Branches                                               `json:"-" dispatch:"private"`
	CommitPulls            delivery.CommitPullReads                                        `json:"-" dispatch:"private"`
	CheckStatesSchedule    CheckStatesSchedule                                             `json:"-" dispatch:"private"`
	CheckStatesHooks       CheckStatesHooks                                                `json:"-" dispatch:"private"`
	ResultsReads           chan struct{}                                                   `json:"-" dispatch:"private"`
	ResultsReadsOnce       sync.Once                                                       `json:"-" dispatch:"private"`
	ResultsReadContext     func(ctx context.Context, dependency string) context.Context    `json:"-" dispatch:"private"`
	ResultsCallSlots       int                                                             `json:"-" dispatch:"private"`
	ResultsGitHubDeadline  time.Duration                                                   `json:"-" dispatch:"private"`
	resultDefaultBranches  singleflight.Group
	ownResultsCalls        *resultsCallPool
	ownResultsCallsOnce    sync.Once
	ownHoldMisses          *delivery.CommitHoldMisses
	ownHoldMissesOnce      sync.Once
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

func (s *Server) storedHeadsReadOn(ctx context.Context, repo, sha string) context.Context {
	if s.StoredHeadsReadContext == nil {
		return ctx
	}
	return s.StoredHeadsReadContext(ctx, repo, sha)
}

const resultsGitHubTimeout = 40 * time.Second

var ErrResultsGitHubDeadline = errors.New("the results read's GitHub deadline passed")

func (s *Server) callSlots() int {
	return cmp.Or(s.ResultsCallSlots, resultsReadCallCap)
}

func (s *Server) GitHubDeadline() time.Duration {
	return cmp.Or(s.ResultsGitHubDeadline, resultsGitHubTimeout)
}

func (s *Server) resultsLog(ctx context.Context) (context.Context, *slog.Logger) {
	id := accesslog.LogID(ctx)
	if id == "" {
		id = uuid.NewString()
	}
	return delivery.WithReadID(ctx, id), s.Log().With("log_id", id)
}

func (s *Server) startResultsComputation(ctx context.Context) (context.Context, func(), error) {
	stop, release := s.Clock().WithTimeoutCause(context.WithoutCancel(ctx), s.GitHubDeadline(), ErrResultsGitHubDeadline)
	if err := s.TakeResultsRead(ctx); err != nil {
		release()
		return nil, nil, err
	}
	// A fixed comparison can still own its lease after the caller leaves. It uses
	// this same deadline until it stores an answer or records the failed attempt.
	computation := delivery.WithCallSlots(ctx, s.resultsCalls().calls, s.callSlots())
	return delivery.WithGitHubDeadline(computation, stop), func() {
		<-s.ResultsReads
		if ctx.Err() == nil {
			release()
		}
	}, nil
}

func (s *Server) holdMisses() *delivery.CommitHoldMisses {
	s.ownHoldMissesOnce.Do(func() {
		pool := s.Deps.Store.Pool
		share := &delivery.SendAllowance{Pool: pool, Name: delivery.ResultsComparisonAllowance, PerHour: delivery.ResultsComparisonSendsPerHour}
		s.ownHoldMisses = &delivery.CommitHoldMisses{
			Pool: pool, GitHub: s.Deps.ResultsGitHubForAPI(),
			Permit: resultsMissPermit(share.Permit),
		}
	})
	return s.ownHoldMisses
}

const resultsReadCallCap = 32

const resultsCallPoolSize = resultsComputationConcurrency * resultsReadConcurrency

type resultsCallPool struct {
	calls chan struct{}
}

func newResultsCallPool() *resultsCallPool {
	return &resultsCallPool{calls: make(chan struct{}, resultsCallPoolSize)}
}

func (p *resultsCallPool) take(ctx context.Context) (func(), error) {
	select {
	case p.calls <- struct{}{}:
		if ctx.Err() != nil {
			<-p.calls
			return nil, context.Cause(ctx)
		}
		return func() { <-p.calls }, nil
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
}

func (d *Deps) InitResultsCalls() {
	d.ChecksDeps.resultsCalls = newResultsCallPool()
}

func (s *Server) resultsCalls() *resultsCallPool {
	if s.Deps.ChecksDeps.resultsCalls != nil {
		return s.Deps.ChecksDeps.resultsCalls
	}
	s.ownResultsCallsOnce.Do(func() { s.ownResultsCalls = newResultsCallPool() })
	return s.ownResultsCalls
}

func (s *Server) resultsReadOn(ctx context.Context, dependency string) context.Context {
	if s.ResultsReadContext == nil {
		return ctx
	}
	return s.ResultsReadContext(ctx, dependency)
}
