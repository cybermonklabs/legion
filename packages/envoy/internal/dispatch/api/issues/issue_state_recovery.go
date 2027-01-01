package issues

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func (s *Server) replayIssueState(w http.ResponseWriter, r *http.Request, point core.IssueStateRecovery, _ []byte) {
	(&Server{Server: s.Server}).WriteStatusChangeAnswer(w, r, point.Answer)
}
