package going

func (s *Server) answersQuestions() bool {
	return s.PlansChanges() && s.AgentReads != nil
}
