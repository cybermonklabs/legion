//go:build testhooks

package testserver

import (
	"context"
	"math"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

func WindowOwedOwners(t testing.TB, deps core.Deps) {
	t.Helper()
	service, ok := DocumentServiceOf(deps.Docs)
	if !ok {
		t.Fatal("the test server holds no document service to run the block-index tick with")
	}
	ctx := context.Background()
	owed := func() int {
		t.Helper()
		documents, err := refs.DocumentsOwedWindows(ctx, deps.Store.Pool, "", math.MaxInt32)
		if err != nil {
			t.Fatalf("count the documents owed windows: %v", err)
		}
		count := len(documents)
		for _, kind := range []refs.ItemKind{refs.ItemComment, refs.ItemMessage, refs.ItemAsk} {
			items, err := refs.ItemsOwedWindows(ctx, deps.Store.Pool, kind, "", math.MaxInt32)
			if err != nil {
				t.Fatalf("count the %ss owed windows: %v", kind, err)
			}
			count += len(items)
		}
		return count
	}
	for left := owed(); ; {
		tick, err := service.ReconcileBlockIndex(ctx, docs.BlockIndexCursors{}, nil)
		if err != nil {
			t.Fatalf("one pass of the block-index reconciliation: %v", err)
		}
		if tick.Windows == 0 {
			return
		}
		now := owed()
		if now >= left {
			t.Fatalf("a pass of the block-index reconciliation windowed %d owners and left %d owed, no fewer than the %d before it: a writer queues them again",
				tick.Windows, now, left)
		}
		left = now
	}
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
