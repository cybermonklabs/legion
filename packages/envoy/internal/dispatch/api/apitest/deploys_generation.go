//go:build testhooks

package apitest

import (
	"net/http"
	"testing"
)

type GenerationDeploy struct {
	ObservedDeploy
	Generation        *int64  `json:"generation"`
	ImageDigest       *string `json:"image_digest"`
	ConfigFingerprint *string `json:"config_fingerprint"`
}

func CurrentGenerationDeploys(t *testing.T, handler http.Handler, version string) []GenerationDeploy {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, "/api/"+version+"/deploys?repo=acme%2Fwidgets", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/%s/deploys: %d %s", version, response.Code, response.Body)
	}
	if version == "v1" {
		return DecodeBody[struct {
			Deploys []GenerationDeploy `json:"deploys"`
		}](t, response).Deploys
	}
	return DecodeBody[struct {
		Items []GenerationDeploy `json:"items"`
	}](t, response).Items
}
