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
	SpecReads              specresults.Reads
	ResultRolesNamed       *metrics.Counter
	ProcessLiveWindow      time.Duration
	ResultsClock           func() time.Time
	CiReadHold             func(ctx context.Context) (context.Context, context.CancelFunc)
	ResultsPrefetched      func()
	ResultsReadingThrough  func(ctx context.Context, repo, sha string)
	ResultsClaiming        func(ctx context.Context, repo, sha string)
	ResultsClaimed         func(ctx context.Context, repo, sha string)
	ResultsStored          func(ctx context.Context, repo, sha string)
	StoredHeadsReadContext func(ctx context.Context, repo, sha string) context.Context
	Branches               delivery.Branches
	CommitPulls            delivery.CommitPullReads
	CheckStatesSchedule    CheckStatesSchedule
	CheckStatesHooks       CheckStatesHooks
	ResultsReads           chan struct{}
	ResultsReadsOnce       sync.Once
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
