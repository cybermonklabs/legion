package kubernetes_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/identitytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/kubernetes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const contractAccount = "system:serviceaccount:example-ns:example-worker"

func TestKubernetesRunsTheIdentityContract(t *testing.T) {
	identitytest.Contract(t, identitytest.Fixture{
		New: func(t *testing.T, issuer string, _ *oidc.Keys, audience string) identity.Provider {
			c, err := kubernetes.LoadConfig(getenv(map[string]string{
				"BROKER_K8S_OIDC_ISSUER":       issuer,
				"BROKER_K8S_OIDC_AUDIENCE":     "https://broker.example/pods",
				"BROKER_EXCHANGE_K8S_AUDIENCE": audience,
				"BROKER_EXCHANGE_ACCOUNTS":     contractAccount + "=ACME=ada@example.com",
			}))
			if err != nil {
				t.Fatalf("kubernetes.LoadConfig: %v", err)
			}
			c.WaitArm = testwait.BoundArm(t)
			p, err := kubernetes.New(c)
			if err != nil {
				t.Fatalf("kubernetes.New: %v", err)
			}
			return p
		},
		Kind:     kubernetes.Kind,
		Audience: "https://broker.example",
		Subject:  contractAccount,
		Claims:   map[string]any{"kubernetes.io": map[string]any{"pod": map[string]any{"uid": "pod-uid-1"}}},
		Want:     identity.Account{Kind: kubernetes.Kind, Address: contractAccount},
		Trades: []identitytest.TradeFixture{{
			TokenType:     kubernetes.SubjectTokenType,
			Claims:        map[string]any{"sub": contractAccount, "kubernetes.io": map[string]any{"pod": map[string]any{"uid": "pod-uid-1"}}},
			WantPrincipal: "account:" + contractAccount,
		}},
	})
}
