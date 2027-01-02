package checkins

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/check-in/report-form", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath, Read: core.ReadNoHistory,
		OwnerRules: []ownerrule.Rule{store.OwnerFiltersTimelinePulls},
		Description: "What a report at the issue's check-in needs before it is written: check_in_id, the issue's title, " +
			"person (the name that people see of the check-in's owner, who reads the report, or the owner's login), " +
			"session_id (the session that sends it), state, issue_open, " +
			"due_at (the due time a report sent now counts for: that of the newest reminder to the session, and before its " +
			"first reminder the next due time), report_id (the comment that is the report for due_at, or null while there is " +
			"none) and tasks, the tasks under way ({task, name, state_from}, in the order of the issue's tasks), each of which " +
			"the report gives a line or names in blocked. A task is under way where the issue's timeline (include=timeline) " +
			"marks it under_way: it is not done and one of its runs past planning began, and state_from is the newest such run. POST /api/v2/issues/{key}/check-in/reports sends the report. Any reader of the " +
			"issue reads it. 404 CHECK_IN_NOT_FOUND where the issue has no check-in that is not removed. 404 ISSUE_NOT_FOUND " +
			"for an issue that does not exist or that the credential cannot read.",
		Handler:  (&Server{Server: s}).readCheckInReportForm,
		Resource: "report-form", Kind: routing.KindReport,
		Shape:    core.RouteShape{Status: http.StatusOK, Response: checkInReportFormView{}},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal, checkInReportFormMissingRefusal},
	}
})
