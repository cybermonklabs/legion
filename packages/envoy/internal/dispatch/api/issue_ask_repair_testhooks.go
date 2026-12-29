//go:build testhooks

package api

import "net/http"

type askRepairHookAnswer struct {
	Opened []string `json:"opened"`
}

func (s *server) repairIssueAsksHook(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if err := s.refuseMissingIssueOnPool(r.Context(), key); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var opened []string
	if _, err := s.repairIssueAsksOf(r.Context(), key, &opened); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if opened == nil {
		opened = []string{}
	}
	WriteJSON(w, http.StatusOK, askRepairHookAnswer{Opened: opened})
}
