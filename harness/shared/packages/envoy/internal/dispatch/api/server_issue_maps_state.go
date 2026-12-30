package api

func registerIssueMapsState(s *server) {
	s.IssueMapWalkLimit = issueMapWalkBound
}
