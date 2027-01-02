package answerkit

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/sightkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func WithLayerRefusals(refusals []routing.StatusBody, decoded, ambiguousID, deletedDocument bool) []routing.StatusBody {
	refusals = slices.Clip(refusals)
	if decoded {
		refusals = append(refusals, routing.StatusBody{Status: http.StatusBadRequest, Body: routing.QueryKeyUnknownBody{}})
	}
	if ambiguousID {
		refusals = append(refusals, routing.StatusBody{Status: http.StatusConflict, Body: wirekit.AmbiguousIDError{}})
	}
	if deletedDocument {
		refusals = append(refusals, routing.StatusBody{Status: http.StatusGone, Body: sightkit.ArtifactDeletedBody{}})
	}
	return refusals
}
