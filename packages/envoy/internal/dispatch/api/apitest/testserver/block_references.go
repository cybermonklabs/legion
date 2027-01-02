//go:build testhooks

package testserver

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func BlockIndexHandler(t *testing.T) (http.Handler, *store.Store) {
	t.Helper()
	handler, database, _ := NewTestServer(t, TestServerOptions{Settle: time.Hour})
	return handler, database
}

func BlockIDsByText(t *testing.T, handler http.Handler, artifactID string) map[string]string {
	t.Helper()
	markdown := apitest.DecodeBody[struct {
		Markdown string `json:"markdown"`
	}](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/text", nil, "alice")).Markdown
	ids := map[string]string{}
	for _, block := range apitest.DecodeBody[[]model.ArtifactBlock](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/blocks", nil, "alice")) {
		ids[markdown[block.From:block.To]] = block.ID
	}
	return ids
}

func EditSpec(t *testing.T, handler http.Handler, key string, ops []map[string]any) model.Version {
	t.Helper()
	return EditIssueDocument(t, handler, key, "spec", ops)
}

func EditIssueDocument(t *testing.T, handler http.Handler, key, slug string, ops []map[string]any) model.Version {
	t.Helper()
	return EditIssueDocumentAs(t, handler, key, slug, "alice", ops)
}

func EditIssueDocumentAs(t *testing.T, handler http.Handler, key, slug, login string, ops []map[string]any) model.Version {
	t.Helper()
	document := apitest.IssueDocumentID(t, handler, key, slug)
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+document+"/edits", map[string]any{
		"ops": ops, "summary": "edit",
		"precondition": map[string]any{"document": apitest.ReadDocumentPrecondition(t, handler, document).Token},
	}, login)
	if response.Code != http.StatusOK {
		t.Fatalf("edit %s of %s as %s: status=%d body=%s", slug, key, login, response.Code, response.Body.String())
	}
	version := apitest.DecodeBody[struct {
		Version *model.Version `json:"version"`
	}](t, response).Version
	if version == nil {
		t.Fatalf("the edit wrote no version: %s", response.Body.String())
	}
	return *version
}
