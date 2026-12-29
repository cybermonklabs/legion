package core

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *Server) CorrectionActor(w http.ResponseWriter, r *http.Request, supplied *model.Actor) (model.Actor, bool) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return model.Actor{}, false
	}
	if !CredentialProvesSession(caller) && !ActorNamesWriter(supplied) && caller.Credential.Holds(model.ScopePerson) {
		return s.ActingPerson(w, r)
	}
	return s.RequireActor(w, r, supplied)
}

type AcceptedComment struct {
	displaymodel.ShapedComment
	Lost *bool `json:"lost"`
}
