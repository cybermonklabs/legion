package access

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Server) postIssuedLogin(w http.ResponseWriter, r *http.Request) {
	login := core.V2Body[cipheroauth.IssuedLogin](r)
	if login.Session == "" || len(login.Session) > store.MaxSessionIDBytes || len(login.Projects) == 0 || slices.Contains(login.Projects, "") {
		core.WriteError(w, r, apicode.InvalidBody, "session and projects are required: the session of the login, and each project that it names")
		return
	}
	if _, err := s.ReadyPool(); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := s.RecordIssuedLogin(r.Context(), login); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
