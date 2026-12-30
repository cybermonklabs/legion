package core

import (
	"net/http"

	"slices"
)

func (s RouteShape) HasRequestBody() bool {
	return s.Request != nil || s.Multipart || s.OpaqueRequest != ""
}

func (route ApiRoute) RichRefusals(shape RouteShape) []StatusBody {
	return WithLayerRefusals(shape.Refusals, route.Decoded(), route.AnswersAmbiguousID(), route.AnswersDeletedDocument())
}

// AnswersDeletedDocument is whether the route refuses a deleted document, whose refusal has a body of its own.
func (route ApiRoute) AnswersDeletedDocument() bool {
	return slices.Contains(route.Refusals, DocumentDeletedRefusal)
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
