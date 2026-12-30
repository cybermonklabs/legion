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
