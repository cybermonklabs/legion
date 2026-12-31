//go:build testhooks

package apitest

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func ListReviews(t *testing.T, handler http.Handler, artifactID string) []model.ArtifactReview {
	t.Helper()
	return EveryRow[model.ArtifactReview](t, handler, "/api/v2/artifacts/"+artifactID+"/reviews", "alice")
}

type ApprovalRequestAsk struct {
	Ask *struct {
		ID       string `json:"id"`
		Question string `json:"question"`
		Approval struct {
			ArtifactID string                      `json:"artifact_id"`
			Version    int                         `json:"version"`
			Documents  []model.AskApprovalDocument `json:"documents"`
		} `json:"approval"`
	} `json:"ask"`
	Version int `json:"version"`
}
