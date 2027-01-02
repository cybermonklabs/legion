package core

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func (s *Server) PrepareIssueClose(w http.ResponseWriter, r *http.Request, key string, input IssueCloseInput, writer IssueWriter) *IssueCloseRequest {
	ctx := r.Context()
	if access.HidesIssue(ctx, key) {
		WriteError(w, r, apicode.IssueNotFound, "issue not found")
		return nil
	}
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil
	}
	request, err := AdmitIssueClose(ctx, pool, key, input, writer)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil
	}
	return request
}
