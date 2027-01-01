package issues

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
)

func (s *Server) createIssue(w http.ResponseWriter, r *http.Request) {
	var input issuekit.CreateIssueInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	issuekit.Of(s.Server).CreateIssueFrom(w, r, input, nil)
}
