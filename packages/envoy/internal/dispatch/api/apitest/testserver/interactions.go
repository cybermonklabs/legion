//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func NewInteractionHandler(t *testing.T, makeDocs func(*store.Store) docs.API, adjust ...func(*api.DepsInput)) (http.Handler, *store.Store) {
	t.Helper()
	handler, database, _, _ := NewInteractionServer(t, makeDocs, adjust...)
	return handler, database
}

func NewInteractionServer(t testing.TB, makeDocs func(*store.Store) docs.API, adjust ...func(*api.DepsInput)) (http.Handler, *store.Store, core.Deps, *api.ServerForTest) {
	t.Helper()
	return newInteractionServer(t, api.RegisterForTest, makeDocs, adjust...)
}

func newInteractionServer(t testing.TB, register RegisterServer, makeDocs func(*store.Store) docs.API, adjust ...func(*api.DepsInput)) (http.Handler, *store.Store, core.Deps, *api.ServerForTest) {
	t.Helper()
	database := storetest.Open(t)
	var docsAPI docs.API
	if makeDocs != nil {
		docsAPI = makeDocs(database)
	}
	apitest.SeedPeople(t, database, "alice", "bob")
	input := api.DepsInput{
		Store:       database,
		Identity:    apitest.HeaderIdentity(database),
		AgentTokens: apitest.SharedAgentTokens(t, "agent-token"),
		Docs:        docsAPI,
		ServerURL:   "https://dispatch.example",
	}
	if docsAPI == nil {
		input = WithDocumentService(t, input)
	}
	for _, change := range adjust {
		change(&input)
	}
	deps, err := api.NewDeps(input)
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
	}
	mux := http.NewServeMux()
	srv := register(mux, t.Context(), deps)
	(*api.ServerReferencesBoundForTest(srv)) = apitest.TestReferencesClosureBound
	testcleanup.Add(t, api.ServerWaitBackgroundFuncForTest(srv))
	return mux, database, deps, srv
}
