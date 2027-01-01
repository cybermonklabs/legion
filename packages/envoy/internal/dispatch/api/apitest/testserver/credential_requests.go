//go:build testhooks

package testserver

import (
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func NewCredentialTestHandler(t *testing.T, brokerURL string) http.Handler {
	t.Helper()
	tokenFile := ""
	if brokerURL != "" {
		tokenFile = apitest.AccountTokenFile(t, apitest.CredentialTestAccountToken)
	}
	return NewCredentialTestHandlerReading(t, brokerURL, tokenFile)
}

func NewCredentialTestHandlerReading(t *testing.T, brokerURL, tokenFile string) http.Handler {
	t.Helper()
	database := storetest.Open(t)
	documentService := docs.New(docs.Deps{
		Store: database, Events: events.NewBroker(), Origins: apitest.TestOrigins, Settle: 20 * time.Millisecond,
	})
	testcleanup.Add(t, func() { _ = documentService.Shutdown(t.Context()) })
	apitest.SeedPeople(t, database, "alice", "bob")
	depsInput := api.DepsInput{
		Store:       database,
		Identity:    apitest.HeaderIdentity(database),
		AgentTokens: apitest.SharedAgentTokens(t, "agent-token"),
		ServerURL:   "https://dispatch.example",
		Docs:        documentService,
		Events:      events.NewBroker(),
	}
	if brokerURL != "" {
		depsInput.AgentSecretsURL = brokerURL
		depsInput.AgentSecretsTokenFile = tokenFile
	}
	deps, err := api.NewDeps(depsInput)
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
	}
	mux := http.NewServeMux()
	testcleanup.Add(t, api.Register(mux, t.Context(), deps).Wait)
	return mux
}
