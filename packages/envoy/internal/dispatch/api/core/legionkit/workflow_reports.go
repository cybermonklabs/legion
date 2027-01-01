package legionkit

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var (
	ErrReportDaemon  = core.Errorf(apicode.RunReportForbidden, core.ReportDaemonRefusal)
	ErrReportMissing = core.Errorf(apicode.RunReportMissing, "this issue and run hold no matching launch or report receipt")
)

var (
	RunReportInputRefusal     = apicode.Refusal{Condition: apicode.RunReportInputInvalid, Code: apicode.RunReportInput}
	RunReportForbiddenRefusal = apicode.Refusal{Condition: apicode.RunReportCallerWrong, Code: apicode.RunReportForbidden}
	RunReportMissingRefusal   = apicode.Refusal{Condition: apicode.RunReportAbsent, Code: apicode.RunReportMissing}
	RunReportConflictRefusal  = apicode.Refusal{Condition: apicode.RunReportDoesNotStand, Code: apicode.RunReportConflict}
)
