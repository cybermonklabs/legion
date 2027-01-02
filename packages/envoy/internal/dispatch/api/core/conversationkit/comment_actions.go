package conversationkit

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (s *Server) CorrectionActor(w http.ResponseWriter, r *http.Request, supplied *model.Actor) (model.Actor, bool) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return model.Actor{}, false
	}
	if CorrectionActsAsPerson(caller, supplied) {
		return s.ActingPerson(w, r)
	}
	return s.RequireActor(w, r, supplied)
}

// CorrectionActorOf is CorrectionActor for an operation: the error refuses the request.
func CorrectionActorOf(callers routing.Callers, supplied *model.Actor) (model.Actor, error) {
	caller, _, err := callers.Admitted()
	if err != nil {
		return model.Actor{}, err
	}
	resolve := func() (any, error) { return callers.From(supplied) }
	if CorrectionActsAsPerson(caller.(model.Actor), supplied) {
		resolve = callers.Person
	}
	actor, err := resolve()
	if err != nil {
		return model.Actor{}, err
	}
	return actor.(model.Actor), nil
}

func CorrectionActsAsPerson(caller model.Actor, supplied *model.Actor) bool {
	return !core.CredentialProvesSession(caller) && !core.ActorNamesWriter(supplied) && caller.Credential.Holds(model.ScopePerson)
}
