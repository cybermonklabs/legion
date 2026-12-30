package api

import (
	"context"
	"runtime/debug"
	"time"
)

// ChangeWriter writes the words of a plan that the person did not give, and says how many tokens
// that took.
type ChangeWriter interface {
	Write(ctx context.Context, system, input string) (string, int, error)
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
