//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func AgentsHandler(t *testing.T, envoyURL string) http.Handler {
	t.Helper()
	return AgentsHandlerWithStore(t, envoyURL, storetest.Open(t))
}

func AgentsHandlerWithStore(t *testing.T, envoyURL string, database *store.Store) http.Handler {
	t.Helper()
	deps := core.Deps{
		Store:       database,
		Identity:    apitest.HeaderIdentity(database),
		AgentTokens: apitest.SharedAgentTokens(t, "agent-token"),
		Envoy:       envoy.New(envoyURL),
	}
	mux := http.NewServeMux()
	served := api.RegisterForTest(mux, t.Context(), deps)
	testcleanup.Add(t, func() { WaitBackgroundOf(t, served) })
	return mux
}

func AnswerListRefilling(w http.ResponseWriter, retryAfter string) {
	if retryAfter != "" {
		w.Header().Set("Retry-After", retryAfter)
	}
	routing.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{
		"error": "envoy: the agent list is refilling; try again in a moment", "code": "refilling",
	})
}
