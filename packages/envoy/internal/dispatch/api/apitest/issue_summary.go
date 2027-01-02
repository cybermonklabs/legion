//go:build testhooks

package apitest

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type UploadedArtifact struct {
	Artifact model.Artifact `json:"artifact"`
	Version  model.Version  `json:"version"`
}

func UploadImage(t *testing.T, handler http.Handler, issueKey, name, pixels string) UploadedArtifact {
	t.Helper()
	return uploadImage(t, handler, issueKey, map[string]string{"name": name}, pixels)
}

// ReplaceImage uploads pixels over the version of the image name that token names.
func ReplaceImage(t *testing.T, handler http.Handler, issueKey, name, pixels, token string) UploadedArtifact {
	t.Helper()
	return uploadImage(t, handler, issueKey, map[string]string{"name": name, "precondition": EncodeUploadBase(t, map[string]string{"document": token})}, pixels)
}

func uploadImage(t *testing.T, handler http.Handler, issueKey string, fields map[string]string, pixels string) UploadedArtifact {
	t.Helper()
	name := fields["name"]
	response := MultipartRequest(t, handler, "/api/v2/artifacts?issue="+issueKey, fields, name, "image/png", PngBytes(pixels), "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("upload %s: status=%d body=%s", name, response.Code, response.Body.String())
	}
	return DecodeBody[UploadedArtifact](t, response)
}

// UploadDocument uploads content to owner as the document name: as its first version, or over the one that stands.
func UploadDocument(t *testing.T, handler http.Handler, owner, name, content string) UploadedArtifact {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodPost, ArtifactsOf(owner), map[string]any{
		"name": name, "content": content,
		"precondition": UploadBaseNamed(t, handler, owner, name),
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("upload %s to %s: status=%d body=%s", name, owner, response.Code, response.Body.String())
	}
	return DecodeBody[UploadedArtifact](t, response)
}
