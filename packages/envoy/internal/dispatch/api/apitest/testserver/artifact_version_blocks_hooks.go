//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func VersionBlocksProcess(t *testing.T, database *store.Store) (http.Handler, func()) {
	t.Helper()
	service := docs.New(docs.Deps{Store: database, Origins: apitest.TestOrigins, Settle: 20 * time.Millisecond})
	deps, err := api.NewDeps(api.DepsInput{
		Store:       database,
		Identity:    apitest.HeaderIdentity(database),
		AgentTokens: apitest.SharedAgentTokens(t, "agent-token"),
		Docs:        service,
		ServerURL:   apitest.TestServerURL,
	})
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
	}
	lifetime, end := context.WithCancel(t.Context())
	mux := http.NewServeMux()
	background := api.Register(mux, lifetime, deps)
	var once sync.Once
	stop := func() {
		once.Do(func() {
			end()
			background.Wait()
			if err := docstest.Shutdown(t, testwait.Context(t), service); err != nil {
				t.Errorf("shut down the process's document service: %v", err)
			}
		})
	}
	testcleanup.Add(t, stop)
	return mux, stop
}
