package checkins

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/check-in", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Read:  core.ReadNoHistory,
		Description: "Read the issue's one check-in that is not removed, null where it has none. Its next_due_at and mark " +
			"are judged at now, Dispatch's check-in clock. Any reader of the issue may call it. 404 ISSUE_NOT_FOUND for an " +
			"issue that does not exist or that the caller may not read.",
		Handler:  (&Server{Server: s}).getIssueCheckIn,
		Resource: "check-in", Kind: routing.KindReport,
		Shape:     core.RouteShape{Status: http.StatusOK, Response: issueCheckInView{}},
		NoCommand: "program-only:check-ins",
		Refusals:  []apicode.Refusal{core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal},
	}
})
