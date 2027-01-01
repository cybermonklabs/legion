package core

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func (s *Server) AdminReaches(r *http.Request, viewer model.Viewer, key string) bool {
	caller, ownSignIn, ok := AdmittedCallerOf(r)
	if !ok {
		return false
	}
	return AdminReachesCaller(viewer, caller, ownSignIn, key, s.Deps.Admins)
}
