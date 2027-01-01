package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
)

func (s *server) deleteArtifactV2(w http.ResponseWriter, r *http.Request) {
	(&documents.Server{Server: s.Server}).DeleteArtifactRequest(w, r, false)
}
