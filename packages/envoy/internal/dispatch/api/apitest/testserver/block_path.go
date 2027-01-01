//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func ReadingServer(t *testing.T, database *store.Store, persist docs.VersionedStore, wrap func(docs.API) docs.API) http.Handler {
	t.Helper()
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: database, Persistence: persist, Events: broker})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documents) })
	var service docs.API = documents
	if wrap != nil {
		service = wrap(documents)
	}
	deps, err := api.NewDeps(api.DepsInput{
		Store:    database,
		Identity: apitest.HeaderIdentity(database),
		Docs:     service,
		Events:   broker,
	})
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
	}
	mux := http.NewServeMux()
	testcleanup.Add(t, api.Register(mux, t.Context(), deps).Wait)
	return mux
}
