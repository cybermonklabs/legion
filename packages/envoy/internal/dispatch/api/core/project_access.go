package core

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Server) AdminReaches(r *http.Request, viewer model.Viewer, key string) bool {
	caller, ownSignIn, ok := AdmittedCallerOf(r)
	if !ok {
		return false
	}
	return AdminReachesCaller(viewer, caller, ownSignIn, key, s.AdminsOrNone(r.Context()))
}

// AdminReachesIn is AdminReaches with the administrators read through q (AdminsOrNoneIn).
func (s *Server) AdminReachesIn(r *http.Request, q store.Queryer, viewer model.Viewer, key string) bool {
	caller, ownSignIn, ok := AdmittedCallerOf(r)
	if !ok {
		return false
	}
	return AdminReachesCaller(viewer, caller, ownSignIn, key, s.AdminsOrNoneIn(r.Context(), q))
}
