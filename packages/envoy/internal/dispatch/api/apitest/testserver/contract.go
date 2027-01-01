//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/ciphertoken/ciphertokentest"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func NewContractRig(t *testing.T, introspection ...*ciphertokentest.StubBroker) *apitest.ContractRig {
	t.Helper()
	broker := ciphertest.NewContractBroker(t, ciphertest.ContractConfig{
		Approver: apitest.ContractApprover, DispatchAccount: apitest.ContractDispatchAccount, DaemonAccount: apitest.ContractDaemonAccount,
		TokenAudience: apitest.ContractTokenAudience, Lease: apitest.PastTheRun, DispatchSignIn: len(introspection) != 0,
	})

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
	input := api.DepsInput{
		Store: dispatchDB, Identity: apitest.HeaderIdentity(dispatchDB),
		ServerURL: "https://dispatch.example", Docs: documentService, Events: events.NewBroker(),
		AgentSecretsURL: broker.URL, AgentSecretsTokenFile: apitest.AccountTokenFile(t, broker.DispatchToken),
	}
	if len(introspection) != 0 {
		input.BrokerTokens = apitest.StubBrokerTokens(t, introspection[0])(dispatchDB)
	}
	deps, err := api.NewDeps(input)
	if err != nil {
		t.Fatalf("new dispatch API dependencies: %v", err)
	}
	brokerClient := deps.AgentSecrets.HTTP
	brokerClient.Transport = oidc.NewArmedTransport(brokerClient.Transport, testwait.BoundArm(t), brokerClient.Timeout)
	brokerClient.Timeout = 0
	dispatchMux := http.NewServeMux()
	served := api.RegisterForTest(dispatchMux, t.Context(), deps)
	testcleanup.Add(t, func() { WaitBackgroundOf(t, served) })

	return &apitest.ContractRig{
		Dispatch: dispatchMux, BrokerURL: broker.URL, Broker: broker,
		DispatchStore: dispatchDB, DispatchToken: broker.DispatchToken,
	}
}
