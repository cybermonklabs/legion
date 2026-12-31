//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func SeedUploadedDocument(t *testing.T, handler http.Handler, issueKey, name, markdown string) string {
	t.Helper()
	created := apitest.PostUpload(t, handler, issueKey, map[string]any{"name": name, "content": markdown})
	if created.Code != http.StatusCreated {
		t.Fatalf("seed %s: status=%d want 201, body=%s", name, created.Code, created.Body.String())
	}
	return apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, created).Artifact.ID
}
