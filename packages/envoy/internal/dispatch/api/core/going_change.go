package core

import "runtime/debug"

// AnswersCard says whether the command bar's card can be answered here: it asks both the answer
// model and the decision model.
func (s *Server) AnswersCard() bool {
	return s.Deps.Answerer != nil && s.Deps.Decider != nil
}

func (s *Server) PlansChanges() bool {
	return s.Deps.Decider != nil && (s.Deps.WritesChanges || s.Deps.writesForTest())
}

func (s *Server) SurviveChange(doing, run string, then func()) {
	if recovered := recover(); recovered != nil {
		s.Log().Error("dispatch: "+doing+" panicked", "run", run, "panic", recovered, "stack", string(debug.Stack()))
		then()
	}
}
