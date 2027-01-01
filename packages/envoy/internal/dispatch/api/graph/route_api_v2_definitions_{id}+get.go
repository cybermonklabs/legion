package graph

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/draftstream"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/definitions/{id}", Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2,
		Sight: routing.SightOwn,
		Read:  core.ReadNoHistory,
		Description: "One of the caller's own definitions (POST /definitions). It is defining until the model finishes, " +
			"then defined or failed. The asking session's answer appears once it comes. Another person's definition " +
			"or one that does not exist answers 404 DEFINITION_NOT_FOUND. It needs the person scope.\n\n" +
			"A request whose Accept names text/event-stream gets the definition's draft in its place, as server-sent events. " +
			"A draft frame carries the meanings so far as {\"definitions\":[{\"words\",\"meaning\"}]}, or null when a new " +
			"attempt starts. The end frame carries {}: read the JSON for the completed result. The stream ends with no end " +
			"frame once the credential that opened it no longer resolves.",
		Handler:  (&Server{Server: s}).getDefinition,
		Resource: "definitions", Kind: routing.KindItem, Key: "{id}",
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: graphkit.DefinitionRead{},
			Opaque:             "a request accepting text/event-stream gets the draft, as event:/data: frames and not one JSON body",
			OpaqueContentTypes: []string{draftstream.MediaType},
		},
		IDs:      &routing.IDRoute{Reason: "a definition's id: a uuid of one person's definition, of no kind a prefix resolves"},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, core.ActingSessionMismatchRefusal, definitionMissingRefusal},
	}
})
