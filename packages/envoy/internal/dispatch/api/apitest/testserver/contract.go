//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/cipherfake"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func NewContractRig(t *testing.T) *apitest.ContractRig {
	t.Helper()
	broker := cipherfake.New()
	brokerServer := httptest.NewServer(broker)
	testcleanup.Add(t, brokerServer.Close)

	dispatchDB := storetest.Open(t)
	documentService := docs.New(docs.Deps{
		Store: dispatchDB, Events: events.NewBroker(), Origins: apitest.TestOrigins, Clock: clocktest.Held(),
	})
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), documentService); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	apitest.SeedPeople(t, dispatchDB, apitest.ContractApprover, apitest.ContractOther)
	deps, err := api.NewDeps(api.DepsInput{
		Store: dispatchDB, Identity: apitest.HeaderIdentity(dispatchDB),
		ServerURL: "https://dispatch.example", Docs: documentService, Events: events.NewBroker(),
		AgentSecretsURL: brokerServer.URL, AgentSecretsTokenFile: apitest.AccountTokenFile(t, apitest.CredentialTestAccountToken),
		BrokerTokens: apitest.StubBrokerTokensAt(t, brokerServer.URL)(dispatchDB),
	})
	if err != nil {
		t.Fatalf("new dispatch API dependencies: %v", err)
	}
	dispatchMux := http.NewServeMux()
	served := app.MountForTest(dispatchMux, t.Context(), deps)
	testcleanup.Add(t, func() { WaitBackgroundOf(t, served) })

	return &apitest.ContractRig{Dispatch: dispatchMux, Broker: broker, BrokerURL: brokerServer.URL, DispatchStore: dispatchDB}
}
