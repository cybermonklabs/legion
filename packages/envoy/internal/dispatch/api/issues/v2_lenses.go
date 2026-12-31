package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func (s *Server) invokeLensV2(w http.ResponseWriter, r *http.Request) {
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	s.invokeLensFrom(w, r, core.V2Body[LensInvocationInput](r))
}
