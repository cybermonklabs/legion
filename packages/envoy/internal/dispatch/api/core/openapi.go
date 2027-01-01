package core

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func (s RouteShape) HasRequestBody() bool {
	return s.Request != nil || s.Multipart || s.OpaqueRequest != ""
}

func (route ApiRoute) RichRefusals(shape RouteShape) []StatusBody {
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

// StoresContent is whether a request to the route may write a document's content: the route declares
// WritesContent, or the entry of one of its cases does.
func (route ApiRoute) StoresContent() bool {
	return route.WritesContent || slices.ContainsFunc(route.Entries, func(entry CaseEntry) bool { return entry.Route.WritesContent })
}

func WithLayerRefusals(refusals []StatusBody, decoded, ambiguousID, deletedDocument bool) []StatusBody {
	refusals = slices.Clip(refusals)
	if decoded {
		refusals = append(refusals, StatusBody{Status: http.StatusBadRequest, Body: QueryKeyUnknownBody{}})
	}
	if ambiguousID {
		refusals = append(refusals, StatusBody{Status: http.StatusConflict, Body: ambiguousIDError{}})
	}
	if deletedDocument {
		refusals = append(refusals, StatusBody{Status: http.StatusGone, Body: ArtifactDeletedBody{}})
	}
	return refusals
}
