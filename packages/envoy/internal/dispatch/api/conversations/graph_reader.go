package conversations

import (
	"fmt"
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func (s *Server) ReadsProjectOf(w http.ResponseWriter, r *http.Request, resolve core.ProjectResolver, missing error) bool {
	_, viewer, ok := s.ActingViewer(w, r)
	if !ok {
		return false
	}
	stop := core.AuthTimeOf(r.Context()).Span()
	project, _, err := resolve(r.Context(), s.Deps.Store.Pool, r)
	stop()
	if err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read the project of %s: %w", r.URL.Path, err))
		return false
	}
	if project == "" || !viewer.Reads(project) {
		s.WriteHandlerError(w, r, missing)
		return false
	}
	return true
}
