//go:build testhooks

package api

import (
	"net/http"
	"testing"
)

func init() { sightWalkSeeds = append(sightWalkSeeds, seedHiddenLabel) }

func seedHiddenLabel(t *testing.T, tour *routeTour, f *sightFixture) {
	t.Helper()
	labeled := dispatchRequest(t, tour.handler, http.MethodPatch, "/api/v1/issues/"+f.hidden.issue,
		map[string]any{"labels": []string{sightHidden + "-label"}}, "alice")
	wantStatus(t, "label HIDDEN's issue", labeled, http.StatusOK)
}
