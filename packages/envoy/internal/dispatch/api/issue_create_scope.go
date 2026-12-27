package api

// issue_create_scope.go keeps the issue-creation permission common to every route that creates
// an issue: both API versions, external imports and the Legion daemon's outage route. The
// request's authenticated credential, retained by requestWriter, decides permission; a body's
// actor, role or session grants nothing. With enforcement off, this check changes no create
// behavior. Existing access, P0 and parent checks still judge an allowed create.
//
// refuseIssueCreateWithoutScope is the check. With enforcement on, a credential that holds
// person always passes. A credential that holds issue-create passes only when it names no project
// (callerProject is empty) or names the project the create names: the broker grants issue-create
// to the pod BROKER_EXCHANGE_ISSUE_CREATE_PODS names, such as a project's controller pod, for its
// one project, so that token creates there and in no other project, though
// access.CredentialCovers lets it write in another public project. A create the deployment grants
// its route passes too (granted: outageIssueGranted for the outage route). Every other credential
// is refused 403 ISSUE_CREATE_SCOPE_REQUIRED, whose challenge names issue-create: one that holds
// neither scope, and one that holds issue-create and names another project. The refusal of the
// outage route names the grant its project lacks, since the daemon never holds either scope.

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func refuseIssueCreateWithoutScope(on bool, writer issueWriter, project string, outage, granted bool) error {
	if !on || granted || writer.credential.Holds(model.ScopePerson) {
		return nil
	}
	var message, input string
	switch {
	case outage && !writer.credential.Holds(model.ScopeIssueCreate):
		message = "the Legion daemon's credential holds no " + model.ScopeIssueCreate + " scope, so it opens project " +
			project + "'s outage issue only where DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS names " + project + ", and it does not"
	case !writer.credential.Holds(model.ScopeIssueCreate):
		message = "issue creation needs a credential that holds the " + model.ScopePerson +
			" scope or the " + model.ScopeIssueCreate + " scope, and this request's holds neither"
	case writer.callerProject != "" && writer.callerProject != project:
		message = "this credential's " + model.ScopeIssueCreate + " scope is bound to project " +
			writer.callerProject + " and cannot create issues in another project"
		input = "project"
	default:
		return nil
	}
	refusal := missingScopeError(model.ScopeIssueCreate, message)
	refusal.code, refusal.input = apicode.IssueCreateScopeRequired, input
	return refusal
}

// outageIssueGranted reports whether the deployment grants project's proven daemon the opening of
// that project's outage issue (DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS). The daemon's broker token
// never holds issue-create, and the controller that holds it runs on the providers whose outage
// the issue records, so the grant belongs to the outage route alone: the same daemon's create on
// either issue API holds no grant.
func (s *server) outageIssueGranted(project string) bool {
	return slices.Contains(s.deps.OutageIssueProjects, project)
}
