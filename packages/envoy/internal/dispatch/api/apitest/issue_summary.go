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
	response := MultipartRequest(t, handler, uploadTarget(IssueOwner(issueKey)), map[string]string{"name": name}, name, "image/png", PngBytes(pixels), "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("upload %s: status=%d body=%s", name, response.Code, response.Body.String())
	}
	return DecodeBody[UploadedArtifact](t, response)
}

// DocumentOwner is the issue that holds a document, or the project of a document that no issue holds.
type DocumentOwner struct{ kind, key string }

func IssueOwner(key string) DocumentOwner { return DocumentOwner{"issue", key} }

func ProjectOwner(key string) DocumentOwner { return DocumentOwner{"project", key} }

func (o DocumentOwner) String() string { return o.kind + " " + o.key }

func uploadTarget(owner DocumentOwner) string {
	return "/api/v1/" + owner.kind + "s/" + owner.key + "/artifacts"
}

func documentsTarget(owner DocumentOwner) string {
	if owner.kind == "issue" {
		owner = ProjectOwner("TEST")
	}
	return "/api/v1/" + owner.kind + "s/" + owner.key + "/artifacts"
}

// UploadDocument writes the first version of the owner's document of that name, or its next one.
func UploadDocument(t *testing.T, handler http.Handler, owner DocumentOwner, name, content string) UploadedArtifact {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodPost, uploadTarget(owner), map[string]any{
		"name": name, "content": content,
		"precondition": UploadBaseNamed(t, handler, documentsTarget(owner), name),
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("upload %s to %s: status=%d body=%s", name, owner, response.Code, response.Body.String())
	}
	return DecodeBody[UploadedArtifact](t, response)
}
