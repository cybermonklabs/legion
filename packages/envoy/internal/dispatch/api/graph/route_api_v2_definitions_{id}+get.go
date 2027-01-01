package graph

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/definitions/{id}", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightOwnForAPI,
		Read:  core.ReadNoHistory,
		Description: "One of the caller's own definitions (POST /definitions). It is defining until the model finishes, " +
			"then defined or failed. The asking session's answer appears once it comes. Another person's definition " +
			"or one that does not exist answers 404 DEFINITION_NOT_FOUND. It needs the person scope.",
		Handler:  (&Server{Server: s}).getDefinition,
		Resource: "definitions", Kind: core.KindItemForAPI, Key: "{id}",
		Shape:    core.RouteShape{Status: http.StatusOK, Response: graphkit.DefinitionRead{}},
		IDs:      &core.IdRoute{Reason: "a definition's id: a uuid of one person's definition, of no kind a prefix resolves"},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, core.ActingSessionMismatchRefusal, definitionMissingRefusal},
	}
})
