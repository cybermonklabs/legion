//go:build testhooks

package testserver

import (
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func OpenTurnAsk(t *testing.T, handler http.Handler, issueKey, question string) string {
	t.Helper()
	response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/asks", map[string]any{
		"question": question, "actor": apitest.SessionActor(),
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("create ask %q: status=%d body=%s", question, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, response).ID
}

func OneConnectionHandler(t *testing.T, deps core.Deps) (http.Handler, uint32) {
	t.Helper()
	_, handler, pid := OneConnectionServerOn(t, deps, deps.Store.Pool.Config())
	return handler, pid
}

func OneConnectionServerOn(t *testing.T, deps core.Deps, config *pgxpool.Config) (*api.ServerForTest, http.Handler, uint32) {
	t.Helper()
	callStore, pid := apitest.OneConnectionStoreOn(t, config)
	callDeps := deps
	callDeps.Store = callStore
	callDeps.Notices = nil
	mux := http.NewServeMux()
	start := time.Now()
	served := api.RegisterForTest(mux, t.Context(), callDeps)
	t.Logf("issue-key connection profile: register routes %s", time.Since(start))
	testcleanup.Add(t, api.ServerBackgroundForTest(served).Wait)
	return served, mux, pid
}
