package api

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func issueCreateScopeRefusal(message string) *apiError {
	refusal := missingScopeError(model.ScopeIssueCreate, message)
	refusal.code = apicode.IssueCreateScopeRequired
	return refusal
}

func refusesIssueCreator(s *server, _ *http.Request, actor model.Actor, _ bool) bool {
	return s.deps.IssueCreateScope && !actor.Credential.Holds(model.ScopePerson) && !actor.Credential.Holds(model.ScopeIssueCreate)
}

func refuseIssueCreateWithNeitherScope(s *server, w http.ResponseWriter, r *http.Request, _ callerRule) {
	s.writeHandlerError(w, r, issueCreateScopeRefusal(issueCreateNeitherScopeText))
}

const issueCreateNeitherScopeText = "issue creation needs a credential that holds the " + model.ScopePerson +
	" scope or the " + model.ScopeIssueCreate + " scope, and this request's holds neither"

func refuseIssueCreateWithoutScope(on bool, writer issueWriter, project string, gated, outage, granted bool) error {
	if !on || granted || writer.credential.Holds(model.ScopePerson) {
		return nil
	}
	switch {
	case outage && !writer.credential.Holds(model.ScopeIssueCreate):
		return issueCreateScopeRefusal("the Legion daemon's credential holds no " + model.ScopeIssueCreate + " scope, so it opens project " +
			project + "'s outage issue only where DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS names " + project + ", and it does not")
	case !gated && !writer.credential.Holds(model.ScopeIssueCreate):
		return issueCreateScopeRefusal(issueCreateNeitherScopeText)
	case writer.callerProject != "" && writer.callerProject != project:
		refusal := issueCreateScopeRefusal("this credential's " + model.ScopeIssueCreate + " scope is bound to project " +
			writer.callerProject + " and cannot create issues in another project")
		refusal.input = "project"
		return refusal
	}
	return nil
}

// outageIssueGranted reports whether the deployment grants project's proven daemon the opening of
// that project's outage issue (DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS). The daemon's broker token
// never holds issue-create, and the controller that holds it runs on the providers whose outage
// the issue records, so the grant belongs to the outage route alone: the same daemon's create on
// either issue API holds no grant.
func (s *server) outageIssueGranted(project string) bool {
	return slices.Contains(s.deps.OutageIssueProjects, project)
}
