package kubernetes_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
)

// TestPodAudiencesIsEachAudienceOnce: PodAudiences answers BROKER_K8S_OIDC_AUDIENCE's audiences,
// then BROKER_EXCHANGE_K8S_AUDIENCE's where it is set and not among them, so a TokenReview of a
// pod's token names each audience the broker takes it for, once.
func TestPodAudiencesIsEachAudienceOnce(t *testing.T) {
	for _, row := range []struct {
		name   string
		config kubernetes.Config
		want   []string
	}{
		{"the pod audiences alone", kubernetes.Config{Audiences: []string{"agent-secrets"}}, []string{"agent-secrets"}},
		{"the exchange audience after them", kubernetes.Config{Audiences: []string{"agent-secrets"}, ExchangeAudience: "broker-exchange"}, []string{"agent-secrets", "broker-exchange"}},
		{"an exchange audience among them, once", kubernetes.Config{Audiences: []string{"agent-secrets"}, ExchangeAudience: "agent-secrets"}, []string{"agent-secrets"}},
		{"no audience", kubernetes.Config{}, nil},
	} {
		if got := row.config.PodAudiences(); !slices.Equal(got, row.want) {
			t.Errorf("%s: PodAudiences() = %v, want %v", row.name, got, row.want)
		}
	}
}
