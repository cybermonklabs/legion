//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func CreateIssueDocument(t *testing.T, handler http.Handler, issueKey, name, content string) model.Artifact {
	t.Helper()
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/artifacts", map[string]string{
		"name": name, "content": content,
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create %s: status=%d body=%s", name, created.Code, created.Body.String())
	}
	return apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, created).Artifact
}

func SeedPlanWithStagedAttributes(t *testing.T, handler http.Handler, issueKey, name, content string) model.Artifact {
	t.Helper()
	restore := pmdoc.CreateStagedForTest()
	defer restore()
	return CreateIssueDocument(t, handler, issueKey, name, content)
}
