package core

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/access"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// viewerHidingRows is the caller's own view, and whether any row is hidden from it.
func (s *Server) ViewerHidingRows(r *http.Request, caller model.Actor) (viewer model.Viewer, hides bool, err error) {
	viewer, err = s.RequestViewer(RequestWithViewer(r, caller).Context())
	return viewer, err == nil && !access.SeesEveryRow(viewer), err
}
