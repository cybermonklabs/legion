package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

func (s *server) readsDocumentProjectOf(w http.ResponseWriter, r *http.Request, resolve core.ProjectResolver, hidden http.HandlerFunc) (*http.Request, bool) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return r, false
	}
	project, _, err := resolve(asof.WithoutCut(r.Context()), s.Deps.Store.Pool, r)
	if err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read the project of %s: %w", r.URL.Path, err))
		return r, false
	}
	if project == "" {
		return r, true
	}
	r = core.RequestWithViewer(r, caller)
	viewer, err := s.RequestViewer(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return r, false
	}
	if !core.ViewerReads(viewer, project) {
		hidden(w, r)
		return r, false
	}
	return r, true
}

func (s *server) viewRequest(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if caller, _, admitted := core.AdmittedCallerOf(r); admitted && caller.Credential != nil {
			r = core.RequestWithViewer(r, caller)
		}
		next(w, r)
	}
}
