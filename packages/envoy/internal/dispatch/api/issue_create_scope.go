package api

// A controller's creation grant is bound to its project even though the access rule
// permits its other writes in public projects. Identity and published roles grant no scope.

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func refuseIssueCreateWithoutScope(on bool, writer issueWriter, project string) error {
	if !on {
		return nil
	}
	var message string
	switch {
	case !writer.credential.Holds(model.ScopeIssueCreate):
		message = "issue creation needs a credential that holds the " + model.ScopeIssueCreate +
			" scope, and this request's does not"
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
