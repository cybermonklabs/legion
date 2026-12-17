package api

// issue_create_scope.go keeps the issue-creation permission common to both API versions and
// external imports. The request's authenticated credential, retained by requestWriter, decides
// permission; a body's actor, role or session grants nothing. With enforcement off, this check
// changes no create behavior. Existing access, P0 and parent checks still judge an allowed create.
//
// refuseIssueCreateWithoutScope is the check. With enforcement on, a credential that holds
// person always passes. A credential that holds issue-create passes only when it names no project
// (callerProject is empty) or names the project the create names: the broker grants issue-create
// to the token of an account entry BROKER_EXCHANGE_ISSUE_CREATE_ACCOUNTS marks, such as a project
// controller's, for its one project, so that token creates there and in no other project, though
// access.CredentialCovers lets it write in another public project. Every
// other credential is refused 403 ISSUE_CREATE_SCOPE_REQUIRED, whose challenge names
// issue-create: one that holds neither scope, and one that holds issue-create and names another
// project.

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func refuseIssueCreateWithoutScope(on bool, writer issueWriter, project string) error {
	if !on || writer.credential.Holds(model.ScopePerson) {
		return nil
	}
	var message string
	switch {
	case !writer.credential.Holds(model.ScopeIssueCreate):
		message = "issue creation needs a credential that holds the " + model.ScopePerson +
			" scope or the " + model.ScopeIssueCreate + " scope, and this request's holds neither"
	case writer.callerProject != "" && writer.callerProject != project:
		message = "this credential's " + model.ScopeIssueCreate + " scope is bound to project " +
			writer.callerProject + " and cannot create issues in another project"
	default:
		return nil
	}
	refusal := missingScopeError(model.ScopeIssueCreate, message)
	refusal.code = apicode.IssueCreateScopeRequired
	return refusal
}
