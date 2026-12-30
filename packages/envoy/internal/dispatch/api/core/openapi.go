// openapi.go emits the OpenAPI 3.1 documents of the Dispatch HTTP API from the route table and the
// Go types each of its routes takes and answers (INFRA-1406): one document per version of the API,
// /api/v1's from the route declarations and the Go types each states as its Shape, and /api/v2's
// from the query, body and answer types each /api/v2 routeRow declares (dispatch://INFRA-4071, R6).
// It is the one generator between the
// server and its clients: the dashboard's and the CLI's TypeScript types are rendered from the
// documents this file writes, so a route the table grows reaches them without anyone hand-writing
// a type for it, and a shape that changes cannot quietly disagree with the handler that answers it.
//
// Nothing here reads the database or opens a listener, as WriteRouteIndex needs neither: the table
// with its test hooks in and reflection over the Go types its routes name are the whole input.
// `envoy-dispatch openapi` writes both ignored aggregates and their committed
// per-path/component entries; --check holds those entries to the emitter.
package core

import (
	"net/http"

	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (s RouteShape) HasRequestBody() bool {
	return s.Request != nil || s.Multipart || s.OpaqueRequest != ""
}

func (route ApiRoute) RichRefusals(shape RouteShape) []routing.StatusBody {
	return WithLayerRefusals(shape.Refusals, route.Decoded(), route.AnswersAmbiguousID())
}

func WithLayerRefusals(refusals []routing.StatusBody, decoded, ambiguousID bool) []routing.StatusBody {
	refusals = slices.Clip(refusals)
	if decoded {
		refusals = append(refusals, routing.StatusBody{Status: http.StatusBadRequest, Body: routing.QueryKeyUnknownBody{}})
	}
	if ambiguousID {
		refusals = append(refusals, routing.StatusBody{Status: http.StatusConflict, Body: ambiguousIDError{}})
	}
	return refusals
}
