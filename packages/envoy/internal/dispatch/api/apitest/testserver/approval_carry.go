//go:build testhooks

package testserver

import (
	"context"
	"fmt"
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

func ApprovalCarryHandler(t *testing.T) http.Handler {
	t.Helper()
	handler, _, _ := SettlingCarryDocuments(t, 20*time.Millisecond)
	return handler
}

func SettlingCarryDocuments(t *testing.T, settle time.Duration) (http.Handler, *store.Store, *docs.Service) {
	t.Helper()
	handler, database, documentService, _ := SettlingCarryServer(t, settle)
	return handler, database, documentService
}

func SettlingCarryServer(t *testing.T, settle time.Duration) (http.Handler, *store.Store, *docs.Service, *api.ServerForTest) {
	t.Helper()
	var documentService *docs.Service
	handler, database, _, served := NewInteractionServer(t, func(database *store.Store) docs.API {
		service := docs.New(docs.Deps{Store: database, Identity: apitest.HeaderIdentity(database), Settle: settle})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), service) })
		documentService = service
		return service
	})
	return handler, database, documentService, served
}

func RequireStateVersionsPast(t *testing.T, handler http.Handler, database *store.Store, artifactID string, number, wrote int) int {
	t.Helper()
	AwaitSettled(t, database, artifactID)
	versions := apitest.DocumentVersions(t, handler, artifactID)
	latest := versions[len(versions)-1].Number
	if latest <= number || wrote > 0 && latest != number+wrote {
		t.Fatalf("latest version = %d, want %d plus the versions the changes of an ask's state since wrote (%d): each settles into one version", latest, number, wrote)
	}
	unchanged := apitest.AskServerAttribute.ReplaceAllString(VersionMarkdown(t, handler, artifactID, number), "")
	for at := number + 1; at <= latest; at++ {
		markdown := VersionMarkdown(t, handler, artifactID, at)
		apitest.RequireNoAnswerAttributes(t, fmt.Sprintf("version %d", at), markdown)
		if stripped := apitest.AskServerAttribute.ReplaceAllString(markdown, ""); stripped != unchanged {
			t.Fatalf("version %d = %s, want version %d's text but for its ask blocks' server-owned attributes:\n%s", at, markdown, number, unchanged)
		}
	}
	return latest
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
