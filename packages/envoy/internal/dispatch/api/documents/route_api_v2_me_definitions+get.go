package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/me/definitions", Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2,
		Sight: routing.SightOwn, FullMembersOnly: true,
		Read: core.ReadNoHistory,
		Description: "GET /definitions takes the place of this route. The caller's own definitions (POST /definitions), one page of them, the newest first: {items, total, " +
			"limit, offset}, items limit definitions (1 to 200, default 50) from offset, and total how many the caller has; " +
			"no other person's. It needs the person scope.",
		Handler:  (&Server{Server: s}).listMyDefinitions,
		Resource: "definitions", Kind: routing.KindCollection,
		Query:       myDefinitionsQuery{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[graphkit.DefinitionRead]{}},
		Refusals:    core.ListRefusals(core.ActingSessionMismatchRefusal),
		RefusalForm: routing.RefusalProblem,
	}
})
