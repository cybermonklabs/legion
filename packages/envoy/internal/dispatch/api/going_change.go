package api

import (
	"context"
	"runtime/debug"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
)

// ChangeWriter writes the words of a plan that the person did not give, within the bound of the
// run's level, and says what the call spent: its tokens and the time it waited for the model pacer.
type ChangeWriter interface {
	Write(ctx context.Context, bound changeplan.Bound, system, input string) (changeplan.Written, error)
}

func (s *server) plansChanges() bool {
	return s.deps.Decider != nil && s.deps.ChangeWriter != nil
}

func (s *server) worksRuns() bool {
	return s.plansChanges() || s.agentSockets.Load() > 0
}

func (s *server) surviveChange(doing, run string, then func()) {
	if recovered := recover(); recovered != nil {
		s.log().Error("dispatch: "+doing+" panicked", "run", run, "panic", recovered, "stack", string(debug.Stack()))
		then()
	}
}

func pauseFor(ctx context.Context, wait time.Duration) error {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
