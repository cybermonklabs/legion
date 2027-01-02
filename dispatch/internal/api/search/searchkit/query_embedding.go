package searchkit

import (
	"cmp"
	"context"
	"fmt"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/duty"
	"github.com/cybermonklabs/legion/dispatch/internal/embed"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

const searchEmbeddingUnavailableLine = "dispatch search: query embedding unavailable, answering keyword-only"

const hedgeCallFailedLine = "dispatch: a query embedding's call to the hedge deployment failed"

func (s *Server) embedQuery(ctx context.Context, q string) ([]float32, error) {
	trace := SearchTraceOf(ctx)
	step := trace.start(searchStepEmbed)
	calls := trace.embedCalls()
	vector, reason, err := s.embedQueryBounded(embed.WithCallLog(ctx, calls), q)
	step.endEmbedding(reason, calls)
	return vector, err
}

func (s *Server) embedQueryBounded(ctx context.Context, q string) ([]float32, string, error) {
	bounded, cancel := s.Clock().WithTimeout(ctx, searchEmbedTimeout)
	defer cancel()
	vectors, err := embed.FirstOf(s.queryEmbedders()...).Embed(bounded, []string{q}, embed.InputQuery)
	if err == nil && len(vectors) != 1 {
		err = fmt.Errorf("embed: embedder returned %d vectors for 1 query text", len(vectors))
	}
	reason := searchFallbackReason(ctx, bounded, err)
	if err != nil {
		return nil, reason, err
	}
	return vectors[0], reason, nil
}

func (s *Server) queryEmbedders() []embed.Embedder {
	if s.Deps.HedgeEmbedder == nil {
		return []embed.Embedder{s.Deps.Embedder, s.Deps.Embedder}
	}
	return []embed.Embedder{s.Deps.Embedder, queryHedge{s.Server}}
}

type queryHedge struct{ s *core.Server }

func (h queryHedge) Embed(ctx context.Context, texts []string, inputType embed.InputType) ([][]float32, error) {
	hedge := h.s.Deps.HedgeEmbedder
	vectors, err := hedge.Embed(ctx, texts, inputType)
	switch {
	case err == nil:
		h.s.HedgeFailing.Store(false)
	case ctx.Err() == nil && h.s.HedgeFailing.CompareAndSwap(false, true):
		h.s.Log().Warn(hedgeCallFailedLine, "identity", hedge.Identity(), "error", err)
	}
	return vectors, err
}

func (h queryHedge) Identity() string     { return h.s.Deps.HedgeEmbedder.Identity() }
func (h queryHedge) Limits() embed.Limits { return h.s.Deps.HedgeEmbedder.Limits() }

type QueryEmbedding struct {
	trace    *SearchTrace
	step     int
	calls    *embed.CallLog
	cancel   context.CancelFunc
	search   context.Context
	clock    clock.Clock
	started  time.Time
	budget   time.Duration
	done     chan struct{}
	vector   []float32
	reason   string
	err      error
	us       int64
	recorded bool
	failure  error
	panicked any
	running  duty.Work
}

func (s *Server) startQueryEmbedding(ctx context.Context, parameters SearchParameters) *QueryEmbedding {
	trace := SearchTraceOf(ctx)
	embedding := &QueryEmbedding{
		trace: trace, step: trace.reserveEmbedding(), calls: trace.embedCalls(), done: make(chan struct{}), search: ctx,
		clock: s.Clock(), started: s.Clock().Now(),
	}
	if !parameters.WaitForMeaning && parameters.Versions == nil {
		embedding.budget = s.queryEmbedBudget()
	}
	ctx, embedding.cancel = context.WithCancel(embed.WithCallLog(ctx, embedding.calls))
	started := time.Now()
	embedding.running.Go(func() {
		defer s.Hooks.AfterQueryEmbedding()
		defer close(embedding.done)
		defer func() { embedding.panicked = recover() }()
		embedding.vector, embedding.reason, embedding.err = s.embedQueryBounded(ctx, parameters.Text)
		embedding.us = time.Since(started).Microseconds()
	})
	return embedding
}

func (s *Server) queryEmbedBudget() time.Duration {
	return cmp.Or(s.EmbedBudget, searchEmbedBudget)
}

func (e *QueryEmbedding) collect(deadline time.Time) (vector []float32, waited bool, err error) {
	if e.recorded {
		return e.vector, false, cmp.Or(e.failure, e.err)
	}
	wait := e.trace.start(SearchStepEmbedWait)
	outcome := core.SearchOutcomeOK
	select {
	case <-e.done:
	default:
		waited = true
		bound := time.NewTimer(time.Until(deadline))
		var budget clock.Timer
		var budgetEnded <-chan time.Time
		if e.budget > 0 {
			budget = e.clock.NewTimerAt(e.started.Add(e.budget))
			budgetEnded = budget.C()
		}
		var ran string
		select {
		case <-e.done:
		case <-bound.C:
			ran = fmt.Sprintf("before %s of the search's bound was left", searchEmbedWaitReserve)
		case <-budgetEnded:
			ran = fmt.Sprintf("within the search's %s for it", e.budget)
		}
		bound.Stop()
		if budget != nil {
			budget.Stop()
		}
		select {
		case <-e.done:
		default:
			e.cancel()
			<-e.done
			if e.err != nil && e.reason == SearchFallbackEmbedCancelled && e.search.Err() == nil {
				outcome, e.reason = core.SearchOutcomeTimedOut, SearchFallbackEmbedTimeout
				err = fmt.Errorf("embedding did not answer %s: %w", ran, e.err)
			}
		}
	}
	e.cancel()
	e.trace.outsideStatement(wait.end(outcome))
	e.record()
	e.trace.noteEmbedding(e.us, e.reason)
	e.failure = cmp.Or(err, e.err)
	return e.vector, waited, e.failure
}

func (e *QueryEmbedding) unavailable() bool {
	return e.recorded && e.err != nil
}

func (e *QueryEmbedding) finish() {
	if e.recorded {
		return
	}
	ended := false
	select {
	case <-e.done:
		ended = true
	default:
	}
	e.cancel()
	<-e.done
	e.record()
	if ended || e.search.Err() != nil {
		e.trace.noteUncollectedEmbedding(e.reason)
	}
}

func (e *QueryEmbedding) record() {
	e.running.Wait()
	e.recorded = true
	if e.panicked != nil {
		panic(e.panicked)
	}
	e.trace.fillEmbedding(e.step, e.us, e.reason, e.calls)
}
