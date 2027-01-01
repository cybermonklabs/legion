package graph

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/definitions", Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2,
		Sight: routing.SightOwn,
		Read:  core.ReadNoHistory,
		Description: "The caller's own definitions (POST /definitions), the newest first: {items, total}, no other person's. items holds " +
			"the newest limit of them (0 to 200, default 50), and total counts all that the caller has: limit=0 answers that " +
			"count alone. It needs the person scope.",
		Handler:  (&Server{Server: s}).listDefinitions,
		Resource: "definitions", Kind: routing.KindCollection,
		List:        routing.ListBounds{Default: routing.DefaultListLimit, Max: routing.MaxListLimit, Counts: true},
		Query:       definitionsQuery{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: DefinitionList{}},
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal, core.LimitRefusal, core.ActingSessionMismatchRefusal},
		RefusalForm: routing.RefusalProblem,
	}
})
