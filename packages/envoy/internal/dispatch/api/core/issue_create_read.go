package core

import (
	"encoding/json"
	"net/http"
)

// AuthorizeStoredIssue holds the replay of a create to the project of the issue it answers, as the
// create itself is held. The answer is kept under the caller's login, which outlives what its
// credential reaches.
func (s *Server) AuthorizeStoredIssue(w http.ResponseWriter, r *http.Request, stored []byte) ([]byte, bool) {
	var issue struct {
		Project string `json:"project"`
	}
	caller, _, _ := AdmittedCallerOf(r)
	writer, err := s.IssueWriterAs(r, caller, caller)
	if err == nil {
		err = json.Unmarshal(stored, &issue)
	}
	if err == nil {
		err = RequireCreateProject(r.Context(), s.Database(), writer, issue.Project)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, false
	}
	return stored, true
}
