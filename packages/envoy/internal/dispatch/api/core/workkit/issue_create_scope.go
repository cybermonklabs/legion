package workkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/callerkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func IssueCreateScopeRefusal(message string) *apicode.Refused {
	refusal := callerkit.MissingScopeError(model.ScopeIssueCreate, message)
	refusal.Code = apicode.IssueCreateScopeRequired
	return refusal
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
