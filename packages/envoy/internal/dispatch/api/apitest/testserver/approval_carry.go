//go:build testhooks

package testserver

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func ApprovalCarryHandler(t *testing.T) http.Handler {
	t.Helper()
	handler, _, _ := SettlingCarryDocuments(t, 20*time.Millisecond)
	return handler
}

func SettlingCarryDocuments(t *testing.T, settle time.Duration) (http.Handler, *store.Store, *docs.Service) {
	t.Helper()
	var documentService *docs.Service
	handler, database := NewInteractionHandler(t, func(database *store.Store) docs.API {
		service := docs.New(docs.Deps{Store: database, Identity: apitest.HeaderIdentity(database), Settle: settle})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), service) })
		documentService = service
		return service
	})
	return handler, database, documentService
}

func VersionMarkdown(t *testing.T, handler http.Handler, artifactID string, number int) string {
	t.Helper()
	version := apitest.DispatchRequest(t, handler, http.MethodGet, fmt.Sprintf("/api/v2/artifacts/%s/versions/%d", artifactID, number), nil, "alice")
	if version.Code != http.StatusOK {
		t.Fatalf("read version %d: status=%d body=%s", number, version.Code, version.Body.String())
	}
	return apitest.DecodeBody[struct {
		Markdown string `json:"markdown"`
	}](t, version).Markdown
}
