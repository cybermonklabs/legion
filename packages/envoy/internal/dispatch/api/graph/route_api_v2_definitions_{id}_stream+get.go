package graph

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/definitions/{id}/stream", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightOwnForAPI,
		Read:  core.ReadNoHistory,
		Description: "GET /definitions/{id} accepting text/event-stream takes the place of this route. A person's own Define " +
			"draft, as server-sent events. A draft frame carries the meanings so far " +
			"as {\"definitions\":[{\"words\",\"meaning\"}]}, or null when a new attempt starts. The end frame carries {}. " +
			"The stream ends with no end frame once the credential that opened it no longer resolves. " +
			"Read GET /definitions/{id} for the completed result. An absent definition or one kept for another person " +
			"answers 404 DEFINITION_NOT_FOUND.",
		Handler:  (&Server{Server: s}).streamDefinition,
		Resource: "stream", Kind: core.KindStreamForAPI,
		Shape: core.RouteShape{
			Status:             http.StatusOK,
			Opaque:             "the draft is a text/event-stream of event:/data: frames, not one JSON body",
			OpaqueContentTypes: []string{"text/event-stream"},
		},
		IDs:      &core.IdRoute{Reason: "a uuid of one person's definition, of no kind a prefix resolves"},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, core.ActingSessionMismatchRefusal, definitionMissingRefusal},
	}
})
