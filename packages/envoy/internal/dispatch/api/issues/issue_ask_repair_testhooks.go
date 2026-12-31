//go:build testhooks

package issues

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

type askRepairHookAnswer struct {
	Opened []string `json:"opened"`
}

func (s *Server) repairIssueAsksHook(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if err := s.RefuseMissingIssueOnPool(r.Context(), key); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var opened []string
	if _, err := s.RepairIssueAsksOf(r.Context(), key, &opened); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if opened == nil {
		opened = []string{}
	}
	core.WriteJSON(w, http.StatusOK, askRepairHookAnswer{Opened: opened})
}
