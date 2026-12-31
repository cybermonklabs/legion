package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
)

func (s *server) replayIssueState(w http.ResponseWriter, r *http.Request, point core.IssueStateRecovery, _ []byte) {
	(&apiissues.Server{Server: s.Server}).WriteStatusChangeAnswer(w, r, point.Answer)
}
