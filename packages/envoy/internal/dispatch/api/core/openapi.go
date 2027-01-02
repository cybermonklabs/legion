package core

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (route ApiRoute) RichRefusals(shape RouteShape) []routing.StatusBody {
	return WithLayerRefusals(shape.Refusals, route.Decoded(), route.AnswersAmbiguousID(), route.AnswersDeletedDocument())
}

// AnswersDeletedDocument is whether the route declares that it refuses a deleted document, whose refusal has a
// body of its own. An /api/v1 route that names that body states it among its own refusals: most of them give
// the refusal and state none.
func (route ApiRoute) AnswersDeletedDocument() bool {
	return route.Version == ApiV2 && slices.ContainsFunc(route.Refusals, func(refusal apicode.Refusal) bool {
		return refusal.Code == apicode.ArtifactDeleted
	})
}
