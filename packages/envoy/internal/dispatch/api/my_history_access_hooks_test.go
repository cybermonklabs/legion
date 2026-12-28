//go:build testhooks

package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func init() { sightWalkSeeds = append(sightWalkSeeds, seedHiddenReviews) }

func seedHiddenReviews(t *testing.T, tour *routeTour, f *sightFixture) {
	t.Helper()
	for _, login := range []string{sightOutsider, sightControl} {
		reviewed := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/artifacts/"+f.hidden.document+"/reviews",
			map[string]any{"state": "changes_requested", "reason": "Keep HIDDEN's notes, " + login}, login)
		wantStatus(t, login+" reviews HIDDEN's document", reviewed, http.StatusCreated)
		f.walkMarkers = append(f.walkMarkers, decodeBody[model.ArtifactReview](t, reviewed).ID)
	}
}
