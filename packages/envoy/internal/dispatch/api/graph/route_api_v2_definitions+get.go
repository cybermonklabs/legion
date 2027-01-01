package graph

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/definitions", Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2,
		Sight: routing.SightOwn,
		Read:  core.ReadNoHistory,
		Description: "The caller's own definitions (POST /definitions), the newest first: {items, total, next}, no other person's. items holds " +
			"at most limit of them (0 to 200, default 50), and total counts all that the caller has: limit=0 answers that " +
			"count alone. " + core.NextPageText + " It needs the person scope.",
		Handler:  (&Server{Server: s}).listDefinitions,
		Resource: "definitions", Kind: routing.KindCollection,
		List:        routing.ListBounds{Default: routing.DefaultListLimit, Max: routing.MaxListLimit, Counts: true},
		Orders:      []keyset.Order{graphkit.DefinitionsNewestFirst},
		Query:       definitionsQuery{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: DefinitionList{}},
		Refusals:    core.NextPageRefusals(core.ActingSessionMismatchRefusal),
		RefusalForm: routing.RefusalProblem,
	}
})
