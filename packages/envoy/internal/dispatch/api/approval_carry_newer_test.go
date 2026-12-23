//go:build testhooks

package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// newerAskAttribute is an attribute of the ask block that this build's manifest does not
// declare and the newer build's manifest (useNewerAskManifest) does.
const newerAskAttribute = "test_newer_attr"

// newerBuildDocuments is a second Dispatch process on database, with its own document service and
// routes, as a newer build serving the same database during a release runs. Its document service
// admits a browser's socket (connectBrowserPeer) as the first process's does.
func newerBuildDocuments(t *testing.T, database *store.Store, settle time.Duration) (http.Handler, *docs.Service) {
	t.Helper()
	service := docs.New(docs.Deps{Store: database, Identity: headerIdentity(database), Settle: settle})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), service) })
	deps, err := NewDeps(DepsInput{
		Store:       database,
		Identity:    headerIdentity(database),
		AgentTokens: sharedAgentTokens(t, "agent-token"),
		Docs:        service,
		ServerURL:   "https://dispatch.example",
	})
	if err != nil {
		t.Fatalf("new API dependencies of the newer build: %v", err)
	}
	mux := http.NewServeMux()
	testcleanup.Add(t, Register(mux, t.Context(), deps).Wait)
	return mux, service
}
