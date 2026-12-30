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
// with no test hook (routes() of a server with the hooks off) and reflection over the Go types its
// routes name are the whole input of the two public documents, in both builds. The testhooks build
// renders a third, the test hooks' own (openapi_testhooks.go), which the production build holds
// no line of.
// `envoy-dispatch openapi` writes the ignored aggregates and their committed per-path/component
// entries for the documents of its build; --check holds those entries to the emitter.
package core

import (
	"net/http"

	"slices"
)

func (s RouteShape) HasRequestBody() bool {
	return s.Request != nil || s.Multipart || s.OpaqueRequest != ""
}

func (route ApiRoute) RichRefusals(shape RouteShape) []StatusBody {
	return WithLayerRefusals(shape.Refusals, route.Decoded(), route.AnswersAmbiguousID())
}

func WithLayerRefusals(refusals []StatusBody, decoded, ambiguousID bool) []StatusBody {
	refusals = slices.Clip(refusals)
	if decoded {
		refusals = append(refusals, StatusBody{Status: http.StatusBadRequest, Body: QueryKeyUnknownBody{}})
	}
	if ambiguousID {
		refusals = append(refusals, StatusBody{Status: http.StatusConflict, Body: ambiguousIDError{}})
	}
	return refusals
}
