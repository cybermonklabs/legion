//go:build testhooks

package apitest

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func ListReviews(t *testing.T, handler http.Handler, artifactID string) []model.ArtifactReview {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/reviews", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list reviews of %s: status=%d body=%s", artifactID, response.Code, response.Body.String())
	}
	return DecodeBody[[]model.ArtifactReview](t, response)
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
