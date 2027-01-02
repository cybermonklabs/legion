//go:build testhooks

package issues

import (
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/issues/issuekit"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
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
	if _, err := issuekit.Of(s.Server).RepairIssueAsksOf(core.WithRestoredAsks(r.Context(), &opened), key); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if opened == nil {
		opened = []string{}
	}
	routing.WriteJSON(w, http.StatusOK, askRepairHookAnswer{Opened: opened})
}
