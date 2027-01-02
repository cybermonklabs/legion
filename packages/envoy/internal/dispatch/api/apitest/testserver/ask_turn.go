//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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

// OneConnectionHandler runs the request on a pool of one connection. It returns a
// storetest.CurrentPID, a function that reads the process id of that connection's backend. The
// backend can change while the request runs: when a limit of the request closes the connection,
// such as the limit on the write that records the use of its session, the pool opens another one.
// Pass the function itself to storetest.WaitForQueuedBehind, which waits for the backend of the
// moment to queue behind a lock the test's transaction holds. A test that reads the locks itself
// calls the function at each look, never once before the request.
func OneConnectionHandler(t *testing.T, deps core.Deps) (http.Handler, storetest.CurrentPID) {
	t.Helper()
	_, handler, pid := OneConnectionServerOn(t, deps, deps.Store.Pool.Config())
	return handler, pid
}

func OneConnectionServerOn(t *testing.T, deps core.Deps, config *pgxpool.Config) (*api.ServerForTest, http.Handler, storetest.CurrentPID) {
	t.Helper()
	callStore, pid := apitest.OneConnectionStoreOn(t, config)
	callDeps := deps
	callDeps.Store = callStore
	callDeps.Notices = nil
	mux := http.NewServeMux()
	served := app.MountForTest(mux, t.Context(), callDeps)
	failOnConflict(t, served)
	testcleanup.Add(t, api.ServerBackgroundForTest(served).Wait)
	return served, mux, pid
}
