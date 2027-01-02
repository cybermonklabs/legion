//go:build testhooks

package testserver

import (
	"context"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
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
		documentService = NewBrowserDocumentService(t, database, logger)
		return documentService
	})
	return documentService, handler, database, served
}

func NewBrowserDocumentService(t testing.TB, database *store.Store, logger *slog.Logger) *docs.Service {
	t.Helper()
	service := docs.New(docs.Deps{
		Store: database, Settle: time.Hour, MarkWait: 50 * time.Millisecond,
		Identity: apitest.HeaderIdentity(database), Logger: logger,
	})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), service) })
	return service
}
