//go:build testhooks

package testserver

import (
	"context"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func BrowserDocumentService(t *testing.T) (*docs.Service, http.Handler, *store.Store) {
	t.Helper()
	documentService, handler, database, _ := BrowserDocumentServer(t)
	return documentService, handler, database
}

func BrowserDocumentServer(t testing.TB) (*docs.Service, http.Handler, *store.Store, *api.ServerForTest) {
	t.Helper()
	return BrowserDocumentServerLoggingTo(t, nil)
}

func BrowserDocumentServerLoggingTo(t testing.TB, logger *slog.Logger) (*docs.Service, http.Handler, *store.Store, *api.ServerForTest) {
	t.Helper()
	var documentService *docs.Service
	handler, database, _, served := NewInteractionServer(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{
			Store: database, Settle: time.Hour, MarkWait: 50 * time.Millisecond,
			Identity: apitest.HeaderIdentity(database), Logger: logger,
		})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	})
	return documentService, handler, database, served
}
