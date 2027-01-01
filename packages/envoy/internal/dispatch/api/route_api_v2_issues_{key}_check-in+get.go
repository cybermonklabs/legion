package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/check-in", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Read:  core.ReadNoHistory,
		Description: "Read the issue's one check-in that is not removed, null where it has none. Its next_due_at and mark " +
			"are judged at now, Dispatch's check-in clock. Any reader of the issue may call it. 404 ISSUE_NOT_FOUND for an " +
			"issue that does not exist or that the caller may not read.",
		Handler:  (&server{Server: s}).getIssueCheckIn,
		Resource: "check-in", Kind: core.KindReportForAPI,
		Shape:     core.RouteShape{Status: http.StatusOK, Response: issueCheckInView{}},
		NoCommand: "program-only:check-ins",
		Refusals:  []apicode.Refusal{core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal},
	}
})
