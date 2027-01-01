//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func UploadVersions(t *testing.T, handler http.Handler, owner, name, contentType string, contents ...[]byte) model.Artifact {
	t.Helper()
	var artifact model.Artifact
	for index, content := range contents {
		fields := map[string]string{"name": name}
		if index > 0 && contentType == "text/markdown" {
			fields["precondition"] = apitest.UploadBaseField(t, handler, artifact.ID)
		}
		response := apitest.MultipartRequest(t, handler, owner+"/artifacts", fields, "upload.bin", contentType, content, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("upload %q to %s: status=%d body=%s", name, owner, response.Code, response.Body.String())
		}
		uploaded := apitest.DecodeBody[struct {
			Artifact model.Artifact `json:"artifact"`
			Version  model.Version  `json:"version"`
		}](t, response)
		if uploaded.Artifact.Name != name || uploaded.Version.Number != index+1 || (index > 0 && uploaded.Artifact.ID != artifact.ID) {
			t.Fatalf("upload %q to %s stored %q as version %d of %s, want version %d of one artifact under that name",
				name, owner, uploaded.Artifact.Name, uploaded.Version.Number, uploaded.Artifact.ID, index+1)
		}
		artifact = uploaded.Artifact
	}
	return artifact
}

func DocumentAtTwoVersions(t *testing.T, handler http.Handler, route apitest.DownloadRoute) model.Artifact {
	t.Helper()
	if !route.ReadsIssue {
		return UploadVersions(t, handler, route.Owner, "roadmap.md", "text/markdown", []byte("# Roadmap\n"), []byte("# Roadmap\n\nRevised.\n"))
	}
	read := apitest.DispatchRequest(t, handler, http.MethodGet, route.Owner+"/artifacts/spec", nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("read the spec of %s: status=%d body=%s", route.Owner, read.Code, read.Body.String())
	}
	spec := apitest.DecodeBody[model.Artifact](t, read)
	edited := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+spec.ID+"/edits", map[string]any{
		"ops":     []map[string]string{{"op": "insert", "after": "end", "markdown": "Revised."}},
		"summary": "Revise the spec",
	}, "alice")
	if edited.Code != http.StatusOK {
		t.Fatalf("edit the spec of %s: status=%d body=%s", route.Owner, edited.Code, edited.Body.String())
	}
	if version := apitest.DecodeBody[struct {
		Version *model.Version `json:"version"`
	}](t, edited).Version; version == nil || version.Number != 2 {
		t.Fatalf("the named edit of the spec of %s wrote %s, want version 2", route.Owner, edited.Body.String())
	}
	return spec
}
