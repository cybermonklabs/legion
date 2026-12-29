//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func WindowOwedOwners(t *testing.T, deps core.Deps) {
	t.Helper()
	service, ok := DocumentServiceOf(deps.Docs)
	if !ok {
		t.Fatal("the test server holds no document service to run the block-index tick with")
	}
	for range 10 {
		tick, err := service.ReconcileBlockIndex(context.Background(), docs.BlockIndexCursors{}, nil)
		if err != nil {
			t.Fatalf("one pass of the block-index reconciliation: %v", err)
		}
		if tick.Windows == 0 {
			return
		}
	}
	t.Fatal("ten passes of the block-index reconciliation still had owners to window")
}

func UploadSearchDocument(t *testing.T, handler http.Handler, issueKey, name, body string) model.Artifact {
	t.Helper()
	uploaded := apitest.MultipartRequest(t, handler, "/api/v1/issues/"+issueKey+"/artifacts", map[string]string{"name": name},
		"body.md", "text/markdown", []byte(body), "alice")
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload %s: status=%d body=%.200s", name, uploaded.Code, uploaded.Body.String())
	}
	return apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact
}
