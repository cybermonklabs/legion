package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/consume-widget", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI, Sight: core.SightPathForAPI,
		Read:        core.ReadNoHistoryNoted("The GitHub client may record rate limits. Reading the live Verification document may queue compaction."),
		Description: "A made-up route.",
		Handler:     (&Server{Server: s}).readIssueClose, Resource: "consume-widget", Kind: core.KindSingletonForAPI, Key: "{key}",
		Shape:     core.RouteShape{Status: http.StatusOK, Response: issueCloseState{}},
		NoCommand: "program-only:verified-close",
		Refusals: core.DocumentRefusals(core.SelectedPlanRefusals(core.UndeclaredKeyRefusal, core.IssueMissingRefusal,
			apicode.Refusal{Condition: apicode.IssueCloseChecksChanged, Code: apicode.IssueChecksChanged})...),
	}
})
