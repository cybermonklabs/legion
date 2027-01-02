// Package runs declares the calls with which Dispatch's own programs bind a run of an issue's task to a worker, give the
// worker its task and read its report. Package issues of internal/dispatch/api holds the handlers (RunOperations).
package runs

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("runs", routing.Policy{Versions: routing.OnlyInternal})

var (
	undeclaredKey     = apicode.Refusal{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown}
	issueMissing      = apicode.Refusal{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound}
	reportInput       = apicode.Refusal{Condition: apicode.RunReportInputInvalid, Code: apicode.RunReportInput}
	reportForbidden   = apicode.Refusal{Condition: apicode.RunReportCallerWrong, Code: apicode.RunReportForbidden}
	noSessionProven   = apicode.Refusal{Condition: apicode.RunReportCallerProvesNoSession, Code: apicode.ActorKind}
	reportMissing     = apicode.Refusal{Condition: apicode.RunReportAbsent, Code: apicode.RunReportMissing}
	projectNotCovered = apicode.Refusal{Condition: apicode.ProjectNotCovered, Code: apicode.ProjectScope}
)
