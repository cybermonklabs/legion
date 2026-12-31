package legionkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var (
	ErrReportDaemon  = core.Errorf(apicode.RunReportForbidden, core.ReportDaemonRefusal)
	ErrReportMissing = core.Errorf(apicode.RunReportMissing, "this issue and run hold no matching launch or report receipt")

	ErrReportHeld = core.Errorf(apicode.RunReportConflict, "the run already holds a report that has not been returned")
)

var (
	RunReportInputRefusal     = apicode.Refusal{Condition: apicode.RunReportInputInvalid, Code: apicode.RunReportInput}
	RunReportForbiddenRefusal = apicode.Refusal{Condition: apicode.RunReportCallerWrong, Code: apicode.RunReportForbidden}
	RunReportMissingRefusal   = apicode.Refusal{Condition: apicode.RunReportAbsent, Code: apicode.RunReportMissing}
	RunReportConflictRefusal  = apicode.Refusal{Condition: apicode.RunReportDoesNotStand, Code: apicode.RunReportConflict}
)
