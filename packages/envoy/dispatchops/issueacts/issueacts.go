// Package issueacts declares the acts that Dispatch's own programs take on the tasks, the launches and
// the waits of an issue. Each stands under /api/internal alone.
package issueacts

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("issue-acts", routing.Policy{
	Versions:  routing.OnlyInternal,
	Sight:     routing.SightPath,
	Scope:     routing.ScopeProject,
	ProjectOf: routing.ProjectPathIssue,
})

var (
	undeclaredKey     = apicode.Refusal{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown}
	issueMissing      = apicode.Refusal{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound}
	inputInvalid      = apicode.Refusal{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput}
	reportForbidden   = apicode.Refusal{Condition: apicode.RunReportCallerWrong, Code: apicode.RunReportForbidden}
	noSessionProven   = apicode.Refusal{Condition: apicode.RunReportCallerProvesNoSession, Code: apicode.ActorKind}
	reportMissing     = apicode.Refusal{Condition: apicode.RunReportAbsent, Code: apicode.RunReportMissing}
	issueClosed       = apicode.Refusal{Condition: apicode.OwnerIssueClosed, Code: apicode.IssueClosed}
	projectNotCovered = apicode.Refusal{Condition: apicode.ProjectNotCovered, Code: apicode.ProjectScope}
	reportConflict    = apicode.Refusal{Condition: apicode.RunReportDoesNotStand, Code: apicode.RunReportConflict}
)
