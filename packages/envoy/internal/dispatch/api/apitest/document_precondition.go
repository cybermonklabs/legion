//go:build testhooks

package apitest

import (
	"context"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type DocumentPreconditionRead struct {
	Markdown string `json:"markdown"`
	Token    string `json:"token"`
}

type DocumentPreconditionBlock struct {
	ID    string `json:"id"`
	Token string `json:"token"`
}

type DocumentPreconditionMismatch struct {
	Scope    string  `json:"scope"`
	BlockID  string  `json:"block_id,omitempty"`
	Expected string  `json:"expected"`
	Current  *string `json:"current"`
}

func ReadDocumentPrecondition(t testing.TB, handler http.Handler, artifactID string) DocumentPreconditionRead {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/text", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read document: status=%d body=%s", response.Code, response.Body.String())
	}
	read := DecodeBody[DocumentPreconditionRead](t, response)
	if read.Token == "" {
		t.Fatal("document read omitted its optimistic-concurrency token")
	}
	return read
}

func ReadDocumentPreconditionBlocks(t *testing.T, handler http.Handler, artifactID string) []DocumentPreconditionBlock {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/blocks", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read blocks: status=%d body=%s", response.Code, response.Body.String())
	}
	blocks := DecodeBody[[]DocumentPreconditionBlock](t, response)
	for _, block := range blocks {
		if block.ID == "" || block.Token == "" {
			t.Fatalf("block precondition token = %#v, want id and token", block)
		}
	}
	return blocks
}

func DocumentMutationCounts(t *testing.T, database *store.Store, artifactID string) (updates, versions, events int) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select
			(select count(*) from doc_updates where artifact_id = $1),
			(select count(*) from artifact_versions where artifact_id = $1),
			(select count(*) from events)
	`, artifactID).Scan(&updates, &versions, &events); err != nil {
		t.Fatalf("count document mutation rows: %v", err)
	}
	return updates, versions, events
}
