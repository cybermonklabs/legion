package core

import "runtime/debug"

func (s *Server) PlansChanges() bool {
	return s.Deps.Decider != nil && (s.Deps.WritesChanges || s.Deps.writesForTest())
}

func (s *Server) SurviveChange(doing, run string, then func()) {
	if recovered := recover(); recovered != nil {
		s.Log().Error("dispatch: "+doing+" panicked", "run", run, "panic", recovered, "stack", string(debug.Stack()))
		then()
	}
}
