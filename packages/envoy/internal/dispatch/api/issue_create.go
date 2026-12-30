package api

import "net/http"

func (s *server) createIssue(w http.ResponseWriter, r *http.Request) {
	s.CreateIssue(w, r)
}
