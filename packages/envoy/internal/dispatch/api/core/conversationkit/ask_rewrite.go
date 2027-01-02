package conversationkit

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/poolguard"
)

var ReviewerActor = model.Actor{Kind: "system", ID: "dispatch-reviewer"}

func (s *Server) PostContext() context.Context {
	lifetime := s.Lifetime
	if lifetime == nil {
		lifetime = context.Background()
	}
	return poolguard.WithTransactionTracking(lifetime)
}

func IntervalOf(d time.Duration) string {
	return fmt.Sprintf("%d milliseconds", d.Milliseconds())
}

type ReviewerCall = dispatchwire.ReviewerCall

func CallsOf(calls []reviewer.Call) []ReviewerCall {
	read := make([]ReviewerCall, len(calls))
	for i, call := range calls {
		read[i] = ReviewerCall{
			Purpose: call.Purpose, Deployment: call.Deployment, Served: lineending.ToLF(call.Served),
			InputTokens: call.Usage.Input, OutputTokens: call.Usage.Output,
			CacheWriteTokens: call.Usage.CacheWrite, CacheReadTokens: call.Usage.CacheRead,
			QueuedMS: call.Queued.Milliseconds(), ElapsedMS: call.Elapsed.Milliseconds(),
			Fault: string(call.Fault),
		}
		if call.Attempts > 1 {
			read[i].Attempts = call.Attempts
		}
	}
	return read
}

func ModelFailure(failed *reviewer.ModelError) string {
	switch {
	case failed.Err != nil && errors.Is(failed.Err, context.DeadlineExceeded):
		return "it did not answer in time"
	case failed.Err != nil:
		return "the call failed"
	}
	return string(failed.Fault)
}

func (s *Server) AskAddress(ctx context.Context, id string) string {
	if facts, err := asks.FactsUnchecked(ctx, s.Deps.Store.Pool, id); err == nil {
		if address := facts.Address(); address != "" {
			return address
		}
	}
	return id
}
