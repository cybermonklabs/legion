package core

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *Server) AdminReaches(r *http.Request, viewer model.Viewer, key string) bool {
	if viewer.Restricted || viewer.Person == "" || !slices.Contains(s.Deps.Admins, viewer.Person) {
		return false
	}
	caller, ownSignIn, ok := AdmittedCallerOf(r)
	if !ok {
		return false
	}
	return ownSignIn || key != "" && caller.Credential != nil && slices.Contains(caller.Credential.Projects, key)
}
