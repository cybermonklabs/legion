package api

// issue_create_scope.go keeps the issue-creation permission common to both API versions and
// external imports. The request's authenticated credential, retained by requestWriter, decides
// permission; a body's actor, role or session grants nothing. With enforcement off, this check
// changes no create behavior. Existing access, P0 and parent checks still judge an allowed create.

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func refuseIssueCreateWithoutScope(on bool, writer issueWriter, project string) error {
	if !on || writer.credential.Holds(model.ScopePerson) {
		return nil
	}
	if writer.credential.Holds(model.ScopeIssueCreate) {
		if writer.callerProject == "" || writer.callerProject == project {
			return nil
		}
		refusal := missingScopeError(model.ScopeIssueCreate,
			"this credential's "+model.ScopeIssueCreate+" scope is bound to project "+writer.callerProject+
				" and cannot create issues in another project")
		refusal.code = apicode.IssueCreateScopeRequired
		return refusal
	}
	refusal := missingScopeError(model.ScopeIssueCreate,
		"issue creation needs a credential that holds the "+model.ScopePerson+
			" scope or the "+model.ScopeIssueCreate+" scope, and this request's holds neither")
	refusal.code = apicode.IssueCreateScopeRequired
	return refusal
}
