package issues

import (
	"net/http"

	issueops "github.com/sjawhar/envoy/dispatchops/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
)

func (s *Server) createIssue(w http.ResponseWriter, r *http.Request) {
	var input issueops.CreateIssueInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	issuekit.Of(s.Server).AnswerIssueCreate(w, r, input)
}
