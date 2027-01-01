//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func CreateCorruptedDocument(t *testing.T, handler http.Handler, database *store.Store, deps core.Deps, issueKey, name string, corrupt func(context.Context, *store.Store, string) error) model.Artifact {
	t.Helper()
	artifact := CreateBeforeDocument(t, handler, issueKey, name)
	CorruptDocument(t, database, deps, artifact.ID, corrupt)
	return artifact
}

func CreateBeforeDocument(t *testing.T, handler http.Handler, issueKey, name string) model.Artifact {
	t.Helper()
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/artifacts", map[string]string{
		"name": name, "content": "before\n",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create document %q: status=%d body=%s", name, created.Code, created.Body.String())
	}
	return apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, created).Artifact
}

func CorruptDocument(t *testing.T, database *store.Store, deps core.Deps, artifactID string, corrupt func(context.Context, *store.Store, string) error) {
	t.Helper()
	documents, ok := DocumentServiceOf(deps.Docs)
	if !ok {
		t.Fatalf("document service is %T, want *docs.Service", deps.Docs)
	}
	if err := documents.Evict(context.Background(), artifactID); err != nil {
		t.Fatalf("evict document before crafted update: %v", err)
	}
	if err := corrupt(context.Background(), database, artifactID); err != nil {
		t.Fatal(err)
	}
}
