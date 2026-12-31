//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	brokerapi "github.com/cybermonklabs/legion/packages/envoy/internal/cipher/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/enroll"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/machine"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/requests"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/aws"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/memory"
	brokerstoretest "github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func NewContractRig(t *testing.T, introspection ...*ciphertokentest.StubBroker) *apitest.ContractRig {
	t.Helper()
	brokerStore := brokerstoretest.Open(t)
	stamps := clocktest.New(DatabaseNow(t, brokerStore.Pool).Truncate(time.Second).Add(-time.Second))

	local := memory.New(
		policytest.Secret("DEEL_API_KEY", apitest.ContractApprover, policy.TierHuman, "deel-v1"),
		policytest.Secret("AUTO_TOKEN", apitest.ContractApprover, policy.TierAgent, "auto-v1"),
		policytest.Secret("SHARED_KEY", policy.OwnerShared, policy.TierHuman, "shared-v1"),
	)
	cur := policytest.Bound(t, policytest.Loader(local), brokerStore, stamps)

	brokerMux := http.NewServeMux()
	brokerServer := httptest.NewServer(brokerMux)
	testcleanup.Add(t, brokerServer.Close)

	issuer := oidctest.New(t)
	issuerKey := apitest.ContractIssuerKey(t)
	issuer.Publish(issuerKey)
	subjects := ciphertest.Identities(t)
	enr, err := enroll.New(&enroll.Service{
		Store: brokerStore, Lease: apitest.PastTheRun, Pod: ciphertest.ClusterPods(t, issuer.URL(), apitest.ContractTokenAudience),
		Issuers:       []oidc.NamedIssuer{{URL: issuer.URL()}},
		ServiceLogins: map[string]enroll.ServiceLogin{apitest.ContractDaemonAccount: {Service: "legion-daemon"}},
		Subjects:      subjects, Policy: subjects.Policy(),
	}, requests.PendingEnder{})
	if err != nil {
		t.Fatalf("enroll.New: %v", err)
	}
	enr.Chain = enroll.NewChainVerifier(brokerStore, brokerServer.URL, time.Minute)
	reqMachine := &requests.Machine{
		Store: brokerStore, Policy: cur, Secrets: local,
		PendingTTL: 12 * time.Hour,
		Audience:   brokerServer.URL, Skew: time.Minute, Replay: enr.Replay, Clock: stamps,
		Subjects: enr.Subjects, Issuers: enr.Issuers,
	}
	reqMachine.Chain = requests.NewChainVerifier(brokerStore, brokerServer.URL, time.Minute, reqMachine.Policy)
	provider := ciphertest.NewOAuthProvider(t, brokerStore, issuer)
	if len(introspection) != 0 {
		oauthStore := oauthstore.New(brokerStore.Pool)
		_, err := oauthStore.Secret(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		provider, err = oauth.New(oauth.Config{
			DeviceLifetime: ciphertest.DeviceLifetime, AccessLifetime: 15 * time.Minute,
			RefreshLifetime: 7 * 24 * time.Hour, VerificationURL: ciphertest.MachineLoginURL,
			ProofSkew: time.Minute, DispatchSignIn: true,
		}, oauthStore)
		if err != nil {
			t.Fatal(err)
		}
	}
	mach, err := machine.New(machine.Service{
		Store: brokerStore, Enroll: enr, Policy: cur,
		Audience: brokerServer.URL, Skew: time.Minute, PendingTTL: apitest.PastTheRun, CredentialLifetime: 7 * 24 * time.Hour,
		OAuth: provider, Replay: enr.Replay, Clock: stamps,
	}, requests.RecordWriter{})
	if err != nil {
		t.Fatalf("machine.New: %v", err)
	}
	dispatchClaims := issuer.Claims(apitest.ContractDispatchAccount, apitest.ContractTokenAudience)
	dispatchClaims["iat"] = time.Now().Add(-5 * time.Second).Unix()
	dispatchToken := issuer.Mint(t, issuerKey, dispatchClaims)
	brokerapi.Register(brokerMux, brokerapi.Deps{
		PublicURL:   brokerServer.URL,
		APIAccounts: map[identity.Account]brokerapi.Account{ciphertest.ClusterAccount(t, apitest.ContractDispatchAccount): ciphertest.Caller(t, "dispatch")},
		Callers:     ciphertest.ClusterCallers(t, issuer.URL(), apitest.ContractTokenAudience),
		Enroll:      enr, Machine: reqMachine, MachineLogin: mach,
		OAuth: provider, DeviceLogin: mach.LoginDevice, TokenHooks: mach.TokenHooks(),
		Proof:  &proof.Verifier{Skew: time.Minute, Lookup: enr.Lookup, LookupLauncher: enr.AuthenticateLauncher, Replay: enr.Replay},
		Policy: cur, SecretsStore: aws.Name, SecretsPrefix: policytest.Prefix,
		Approval: ciphertest.NewApprovalPage(t, ciphertest.SignIn(issuer, issuerKey), brokerServer.URL, brokerStore, reqMachine),
		Clock:    clocktest.TimeoutsAtGiveUp(t, clock.Real()),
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
		AgentSecretsURL: brokerServer.URL, AgentSecretsTokenFile: apitest.AccountTokenFile(t, dispatchToken),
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
		Dispatch: dispatchMux, BrokerURL: brokerServer.URL, BrokerStore: brokerStore, Issuer: issuer, IssuerKey: issuerKey,
		DispatchStore: dispatchDB, DispatchToken: dispatchToken,
		RequestMachine: reqMachine, MachineLogins: mach, Clock: stamps,
	}
}
