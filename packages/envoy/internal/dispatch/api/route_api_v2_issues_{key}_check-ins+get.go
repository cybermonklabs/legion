package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/check-ins", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Read:  core.ReadNoHistory,
		Description: "List the check-ins of an issue that are not removed, in the threads the caller can read, oldest first, " +
			"with settings, the issue's prompt and interval, null where the issue has none. Each check-in's next_due_at and mark " +
			"are judged at now, Dispatch's check-in clock. Any reader of the issue may call it. 404 ISSUE_NOT_FOUND for an issue " +
			"that does not exist or that the caller may not read.",
		Handler:  (&server{Server: s}).listIssueCheckIns,
		Resource: "check-ins", Kind: core.KindReportForAPI,
		Shape:     core.RouteShape{Status: http.StatusOK, Response: issueCheckInsView{}},
		NoCommand: "program-only:check-ins",
		Refusals:  []apicode.Refusal{core.UndeclaredKeyRefusal, core.IssueMissingRefusal},
	}
})
