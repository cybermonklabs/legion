package issues

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func (s *Server) createIssue(w http.ResponseWriter, r *http.Request) {
	var input core.CreateIssueInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.CreateIssueFrom(w, r, input, nil)
}
