package graph

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/definitions", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightOwnForAPI,
		Read:  core.ReadNoHistory,
		Description: "The caller's own definitions (POST /definitions), the newest first: {items, total}, no other person's. items holds " +
			"the newest limit of them (0 to 200, default 50), and total counts all that the caller has: limit=0 answers that " +
			"count alone. It needs the person scope.",
		Handler:  (&Server{Server: s}).listDefinitions,
		Resource: "definitions", Kind: core.KindCollectionForAPI,
		List:        core.ListBoundsForAPI{Default: core.DefaultListLimit, Max: core.MaxListLimitForAPI, Counts: true},
		Query:       definitionsQuery{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: DefinitionList{}},
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal, core.LimitRefusal, core.ActingSessionMismatchRefusal},
		RefusalForm: core.RefusalProblem,
	}
})
