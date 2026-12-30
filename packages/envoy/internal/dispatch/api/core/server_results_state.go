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
	Branches               delivery.Branches                                               `json:"-" dispatch:"private"`
	CommitPulls            delivery.CommitPullReads                                        `json:"-" dispatch:"private"`
	CheckStatesSchedule    CheckStatesSchedule                                             `json:"-" dispatch:"private"`
	CheckStatesHooks       CheckStatesHooks                                                `json:"-" dispatch:"private"`
	ResultsReads           chan struct{}                                                   `json:"-" dispatch:"private"`
	ResultsReadsOnce       sync.Once                                                       `json:"-" dispatch:"private"`
	// namedBasisHeadsFault injects an error after reading issue heads for a named basis.
	namedBasisHeadsFault func() error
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
