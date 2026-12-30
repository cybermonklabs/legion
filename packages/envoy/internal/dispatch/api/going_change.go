package api

func (s *server) worksRuns() bool {
	return s.PlansChanges() || s.AgentSockets.Load() > 0
}
