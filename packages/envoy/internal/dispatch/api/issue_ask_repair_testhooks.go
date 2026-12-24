//go:build testhooks

package api

import "net/http"

type askRepairHookAnswer struct {
	Opened []string `json:"opened"`
}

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
