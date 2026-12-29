package kubernetes_test

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/kubernetes"
)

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
