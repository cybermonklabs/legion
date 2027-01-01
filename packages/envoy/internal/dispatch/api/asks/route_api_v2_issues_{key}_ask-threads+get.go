package asks

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	askroutes "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"net/http"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/ask-threads", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Read:  core.ReadNoHistory,
		Description: core.ThreadLogText(
			"List an issue's asks by the last activity in their threads. An ask's thread is the ask, each comment whose ask_id names it, "+
				"and the answer and the resolution that the ask holds now, each at its own time and by its own actor; one that a later one "+
				"replaced is no entry. Each item is the ask as GET /api/v2/issues/{key}/asks answers it, and last_activity_at.",
			"state=all (the default), open, answered or resolved. include=thread adds each ask's thread.",
			core.IncludedPageLimitText(core.ThreadList, askroutes.AskThreadsV2Query{})),
		Handler:  (&Server{Server: s}).listIssueAskThreadsV2,
		Resource: "ask-threads", Kind: routing.KindLog, Position: core.ThreadPosition,
		Query:    askroutes.AskThreadsV2Query{},
		List:     core.ThreadList,
		Shape:    core.RouteShape{Status: http.StatusOK, Response: core.Page[askroutes.AskThreadV2]{}},
		Refusals: documentkit.ThreadLogRefusals(core.ActingSessionMismatchRefusal),
	}
})
