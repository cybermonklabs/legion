package core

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

func (s *Server) PlansChanges() bool {
	return s.Deps.Decider != nil && s.Deps.ChangeWriter != nil
}

func (s *Server) SurviveChange(doing, run string, then func()) {
	if recovered := recover(); recovered != nil {
		s.Log().Error("dispatch: "+doing+" panicked", "run", run, "panic", recovered, "stack", string(debug.Stack()))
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
