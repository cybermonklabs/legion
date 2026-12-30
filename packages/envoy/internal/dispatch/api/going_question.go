package api

func (s *server) answersQuestions() bool {
	return s.PlansChanges() && s.AgentReads != nil
}
