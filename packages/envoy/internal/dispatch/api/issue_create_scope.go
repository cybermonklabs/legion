package api

// issue_create_scope.go keeps the issue-creation permission common to both API versions and
// external imports. The request's authenticated credential decides permission; a body's actor,
// role or session grants nothing. With enforcement off, it changes no create behavior. Existing
// access, P0 and parent checks still judge an allowed create.
//
// With enforcement on, a credential that holds person or issue-create may create, and the routes'
// caller rule refuses every other before the request's body is read (callerIssueCreator,
// refusesIssueCreator). A credential that holds issue-create and not person, and names one project
// (callerProject), creates in that project alone: the broker grants issue-create to the pod
// BROKER_EXCHANGE_ISSUE_CREATE_PODS names, such as a project's controller pod, for its one project,
// so that token creates there and in no other project, though access.CredentialCovers lets it
// write in another public project. The create checks that against the project its body names
// (refuseIssueCreateWithoutScope). Both refuse 403 ISSUE_CREATE_SCOPE_REQUIRED, whose challenge
// names issue-create (issueCreateScopeRefusal).

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// issueCreateScopeRefusal is the 403 ISSUE_CREATE_SCOPE_REQUIRED of an issue create, with
// message, under the challenge of the issue-create scope.
func issueCreateScopeRefusal(message string) *apiError {
	refusal := missingScopeError(model.ScopeIssueCreate, message)
	refusal.code = apicode.IssueCreateScopeRequired
	return refusal
}

// refusesIssueCreator is callerIssueCreator's test of the caller the scope part admitted: with
// enforcement on, a credential that holds neither person nor issue-create.
func refusesIssueCreator(s *server, _ *http.Request, actor model.Actor, _ bool) bool {
	return s.deps.IssueCreateScope && !actor.Credential.Holds(model.ScopePerson) && !actor.Credential.Holds(model.ScopeIssueCreate)
}

// refuseIssueCreateWithNeitherScope is callerIssueCreator's refusal of a caller its test refuses
// (refusesIssueCreator).
func refuseIssueCreateWithNeitherScope(s *server, w http.ResponseWriter, r *http.Request, _ callerRule) {
	s.writeHandlerError(w, r, issueCreateScopeRefusal("issue creation needs a credential that holds the "+model.ScopePerson+
		" scope or the "+model.ScopeIssueCreate+" scope, and this request's holds neither"))
}

// refuseIssueCreateWithoutScope is the create's check of the project its body names: with
// enforcement on, a credential that holds issue-create and not person, which is every credential
// that holds no person the caller rule admits, and names one project creates in that project
// alone.
func refuseIssueCreateWithoutScope(on bool, writer issueWriter, project string) error {
	if !on || writer.credential.Holds(model.ScopePerson) || writer.callerProject == "" || writer.callerProject == project {
		return nil
	}
	return issueCreateScopeRefusal("this credential's " + model.ScopeIssueCreate + " scope is bound to project " +
		writer.callerProject + " and cannot create issues in another project")
}
