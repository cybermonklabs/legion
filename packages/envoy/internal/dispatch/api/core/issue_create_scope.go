package core

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

func IssueCreateScopeRefusal(message string) *apicode.Refused {
	refusal := MissingScopeError(model.ScopeIssueCreate, message)
	refusal.Code = apicode.IssueCreateScopeRequired
	return refusal
}

func refusesIssueCreator(s *Server, _ *http.Request, actor model.Actor, _ bool) bool {
	return s.Deps.IssueCreateScope && !actor.Credential.Holds(model.ScopePerson) && !actor.Credential.Holds(model.ScopeIssueCreate)
}

func refuseIssueCreateWithNeitherScope(s *Server, w http.ResponseWriter, r *http.Request, _ routing.Caller) {
	s.WriteHandlerError(w, r, IssueCreateScopeRefusal(IssueCreateNeitherScopeText))
}

const IssueCreateNeitherScopeText = "issue creation needs a credential that holds the " + model.ScopePerson +
	" scope or the " + model.ScopeIssueCreate + " scope, and this request's holds neither"

func RefuseIssueCreateWithoutScope(on bool, writer IssueWriter, project string, gated, outage, granted bool) error {
	if !on || granted || writer.Credential.Holds(model.ScopePerson) {
		return nil
	}
	switch {
	case outage && !writer.Credential.Holds(model.ScopeIssueCreate):
		return IssueCreateScopeRefusal("the Legion daemon's credential holds no " + model.ScopeIssueCreate + " scope, so it opens project " +
			project + "'s outage issue only where DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS names " + project + ", and it does not")
	case !gated && !writer.Credential.Holds(model.ScopeIssueCreate):
		return IssueCreateScopeRefusal(IssueCreateNeitherScopeText)
	case !writer.CallerProject.Allows(project):
		refusal := IssueCreateScopeRefusal("this credential's " + model.ScopeIssueCreate + " scope is bound to " +
			writer.CallerProject.Named() + " and cannot create issues in another project")
		refusal.Input = "project"
		return refusal
	}
	return nil
}
