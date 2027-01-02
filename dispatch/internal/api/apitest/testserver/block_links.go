//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

func UploadIssueDocument(t testing.TB, handler http.Handler, key, name, markdown string) model.Artifact {
	t.Helper()
	response := apitest.IssueDocumentUpload(t, handler, key, name, markdown)
	if response.Code != http.StatusCreated {
		t.Fatalf("upload %s: status=%d body=%s", name, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, response).Artifact
}
