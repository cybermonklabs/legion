package core

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func refusesIssueCreator(s *Server, _ *http.Request, actor model.Actor, _ bool) bool {
	return s.Deps.IssueCreateScope && !actor.Credential.Holds(model.ScopePerson) && !actor.Credential.Holds(model.ScopeIssueCreate)
}

func refuseIssueCreateWithNeitherScope(s *Server, w http.ResponseWriter, r *http.Request, _ routing.Caller) {
	s.WriteHandlerError(w, r, IssueCreateScopeRefusal(IssueCreateNeitherScopeText))
}
