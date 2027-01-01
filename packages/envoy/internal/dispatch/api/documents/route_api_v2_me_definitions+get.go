package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/me/definitions", Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2,
		Sight: routing.SightOwn,
		Read:  core.ReadNoHistory,
		Description: "GET /definitions takes the place of this route. The caller's own definitions (POST /definitions), one page of them, the newest first: {items, total, " +
			"limit, offset, next}, items at most limit definitions (0 to 200, default 50), and total how many the caller has, which " +
			"limit=0 answers alone; no other person's. " + core.NextPageOrOffsetText + " It needs the person scope.",
		Handler:  (&Server{Server: s}).listMyDefinitions,
		Resource: "definitions", Kind: routing.KindCollection,
		Query:       myDefinitionsQuery{},
		List:        routing.ListBounds{Default: routing.DefaultListLimit, Max: routing.MaxListLimit, Counts: true},
		Orders:      []keyset.Order{graphkit.DefinitionsNewestFirst},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.NextPage[graphkit.DefinitionRead]{}},
		Refusals:    core.NextPageOrOffsetRefusals(core.ActingSessionMismatchRefusal),
		RefusalForm: routing.RefusalProblem,
	}
})
