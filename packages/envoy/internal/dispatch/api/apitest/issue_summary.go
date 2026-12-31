//go:build testhooks

package apitest

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type UploadedArtifact struct {
	Artifact model.Artifact `json:"artifact"`
	Version  model.Version  `json:"version"`
}

func UploadImage(t *testing.T, handler http.Handler, issueKey, name, pixels string) UploadedArtifact {
	t.Helper()
	response := MultipartRequest(t, handler, "/api/v1/issues/"+issueKey+"/artifacts", map[string]string{"name": name}, name, "image/png", PngBytes(pixels), "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("upload %s: status=%d body=%s", name, response.Code, response.Body.String())
	}
	return DecodeBody[UploadedArtifact](t, response)
}

func UploadDocument(t *testing.T, handler http.Handler, owner, name, content string) UploadedArtifact {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodPost, owner+"/artifacts", map[string]any{
		"name": name, "content": content,
		"precondition": UploadBaseNamed(t, handler, owner+"/artifacts", name),
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("upload %s to %s: status=%d body=%s", name, owner, response.Code, response.Body.String())
	}
	return DecodeBody[UploadedArtifact](t, response)
}
