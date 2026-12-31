//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func BlockAskHandlerWithDocuments(t *testing.T, adjust ...func(*api.DepsInput)) (http.Handler, *store.Store, *docs.Service) {
	t.Helper()
	var documentService *docs.Service
	handler, database := NewInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{
			Store: database, Identity: apitest.HeaderIdentity(database), Settle: 20 * time.Millisecond,
		})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	}, adjust...)
	return handler, database, documentService
}

func BlockAskHandler(t *testing.T) (http.Handler, *store.Store) {
	t.Helper()
	handler, database, _ := BlockAskHandlerWithDocuments(t)
	return handler, database
}

func ReadBlockAsk(t *testing.T, handler http.Handler, askID string) model.Ask {
	t.Helper()
	read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+askID, nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("read ask: status=%d body=%s", read.Code, read.Body.String())
	}
	return apitest.DecodeBody[struct {
		Ask model.Ask `json:"ask"`
	}](t, read).Ask
}

func DocumentMarkdown(t *testing.T, handler http.Handler, artifactID string) string {
	t.Helper()
	text := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/text", nil, "alice")
	if text.Code != http.StatusOK {
		t.Fatalf("read document text: status=%d body=%s", text.Code, text.Body.String())
	}
	return apitest.DecodeBody[struct {
		Markdown string `json:"markdown"`
	}](t, text).Markdown
}
