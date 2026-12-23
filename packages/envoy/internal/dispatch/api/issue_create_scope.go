package api

// issue_create_scope.go keeps the issue-creation permission common to every route that creates
// an issue: both API versions, external imports and the Legion daemon's outage route. The
// request's authenticated credential, retained by requestWriter, decides permission; a body's
// actor, role or session grants nothing. With enforcement off, this check changes no create
// behavior. Existing access, P0 and parent checks still judge an allowed create.
//
// On an issue route the caller rule (callerIssueCreator) refuses a credential that holds neither
// scope before the body is read; refuseIssueCreateWithoutScope is the rest of the check, and the
// whole of it for the outage route and a command-bar run's plan. With enforcement on, a credential
// that holds person always passes. A credential that holds issue-create passes only when it names no project
// (callerProject is empty) or names the project the create names: the broker grants issue-create
// to the pod BROKER_EXCHANGE_ISSUE_CREATE_PODS names, such as a project's controller pod, for its
// one project, so that token creates there and in no other project, though
// access.CredentialCovers lets it write in another public project. A create the deployment grants
// its route passes too (granted: outageIssueGranted for the outage route). Every other credential
// is refused 403 ISSUE_CREATE_SCOPE_REQUIRED, whose challenge names issue-create: one that holds
// neither scope, and one that holds issue-create and names another project. The refusal of the
// outage route names the grant its project lacks, since the daemon never holds either scope.

import (
	"net/http"
	"slices"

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
	s.writeHandlerError(w, r, issueCreateScopeRefusal(issueCreateNeitherScopeText))
}

const issueCreateNeitherScopeText = "issue creation needs a credential that holds the " + model.ScopePerson +
	" scope or the " + model.ScopeIssueCreate + " scope, and this request's holds neither"

// refuseIssueCreateWithoutScope is the check of a create its caller rule does not decide whole:
// with enforcement on, a credential that holds issue-create and not person and names one project
// creates in that project alone. Where no callerIssueCreator gate ran (gated false), it is also
// that rule's decision: the outage route's daemon, whose rule is callerProjectDaemon, opens its
// project's outage issue only where the deployment grants that project (granted), and a
// command-bar run's plan, which no route's gate runs, needs person or issue-create.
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
		return issueCreateScopeRefusal("this credential's " + model.ScopeIssueCreate + " scope is bound to project " +
			writer.callerProject + " and cannot create issues in another project")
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
