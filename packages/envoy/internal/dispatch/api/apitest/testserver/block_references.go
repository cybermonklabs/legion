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
	document := apitest.ReadVersionBlocks(t, handler, "/api/v2/artifacts/"+artifactID+"?include=text,blocks")
	ids := map[string]string{}
	for _, block := range *document.Blocks {
		ids[document.Markdown[block.From:block.To]] = block.ID
	}
	return ids
}

func EditSpec(t *testing.T, handler http.Handler, key string, ops []map[string]any) model.Version {
	t.Helper()
	return EditIssueDocument(t, handler, key, "spec", ops)
}

// EditSpecFrom is EditSpec with the precondition that the caller read.
func EditSpecFrom(t *testing.T, handler http.Handler, key string, precondition map[string]string, ops []map[string]any) model.Version {
	t.Helper()
	return EditIssueDocumentFrom(t, handler, key, "spec", "alice", precondition, ops)
}

func EditIssueDocument(t *testing.T, handler http.Handler, key, slug string, ops []map[string]any) model.Version {
	t.Helper()
	return EditIssueDocumentAs(t, handler, key, slug, "alice", ops)
}

func EditIssueDocumentAs(t *testing.T, handler http.Handler, key, slug, login string, ops []map[string]any) model.Version {
	t.Helper()
	return EditIssueDocumentFrom(t, handler, key, slug, login, nil, ops)
}

// EditIssueDocumentFrom is EditIssueDocumentAs with the precondition that the caller read.
func EditIssueDocumentFrom(t *testing.T, handler http.Handler, key, slug, login string, precondition map[string]string, ops []map[string]any) model.Version {
	t.Helper()
	body := map[string]any{"ops": ops, "summary": "edit"}
	if precondition != nil {
		body["precondition"] = precondition
	}
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+apitest.IssueDocumentID(t, handler, key, slug)+"/edits", body, login)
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
