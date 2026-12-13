//go:build testhooks

package api

import "net/http"

// askRepairHookAnswer is what the ask repair's test hook answers: the ids of the asks the repair
// opened again, oldest first, an empty list where it opened none.
type askRepairHookAnswer struct {
	Opened []string `json:"opened"`
}

// repairIssueAsksHook runs the repair in this process alone, under the issue's owner lock, so a
// driver can test one issue without waiting for the interval's pass over every candidate issue.
func (s *server) repairIssueAsksHook(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	var opened []string
	if _, err := s.repairIssueAsksOf(r.Context(), r.PathValue("key"), &opened); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if opened == nil {
		opened = []string{}
	}
	WriteJSON(w, http.StatusOK, askRepairHookAnswer{Opened: opened})
}
