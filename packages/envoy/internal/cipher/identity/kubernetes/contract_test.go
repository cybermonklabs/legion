package kubernetes_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/identitytest"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/testwait"
)

const contractAccount = "system:serviceaccount:example-ns:example-worker"

// TestKubernetesRunsTheIdentityContract runs the contract on the provider a deployment of one
// cluster configures, BROKER_K8S_OIDC_ISSUER set to the issuer's bare URL, which the provider
// reads itself rather than through the key set the contract read, at the test's give-up
// (testwait.BoundArm) rather than at the set's own bounds: the contract measures none of them.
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

func TestPrincipalSpellsTodaysAccountPrincipal(t *testing.T) {
	if got := kubernetes.Principal("system:serviceaccount:a:b"); got != "account:system:serviceaccount:a:b" {
		t.Fatalf("Principal = %q, want account:system:serviceaccount:a:b", got)
	}
}
