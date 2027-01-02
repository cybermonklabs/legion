package policy_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/memory"
)

func TestATailscaleFederationProfileWithNoProxyTakesTheNameOfTheSecretItSupersedes(t *testing.T) {
	const (
		source = "TAILNET_READ_TOKEN"
		name   = "TAILNET_READ"
	)
	for _, row := range []struct {
		name, supersededBy string
		served             bool
	}{
		{"superseded by the profile's source", source, true},
		{"superseded by another secret", "OTHER_TOKEN", false},
		{"not superseded", "", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			stored := policytest.Secret(name, appOwner, policy.TierAgent, "stored-v1")
			if row.supersededBy != "" {
				stored.Tags[policy.TagSupersededBy] = row.supersededBy
			}
			federated := policytest.TypeSecret(source, policy.OwnerShared, policy.TierAgent, policy.TypeTailscaleFederation, policytest.TypeValue(policy.TypeTailscaleFederation))
			federated.Tags[policy.TagRequesters] = daemonService
			cur, _ := profiled(t, []memory.Secret{stored, federated}, `{"name": "`+name+`", "source": "`+source+`"}`)
			set := cur.Get()
			if !row.served {
				refusedProfile(t, set, name, policy.ReasonProfileNameTaken)
				return
			}
			if served := servedProfile(t, set, name); served.Type() != policy.TypeTailscaleFederation || served.Tier != policy.TierAgent || served.Proxy != "" {
				t.Fatalf("%s = %+v; want the agent-tier profile of %s, behind no kind", name, served, source)
			}
			for _, requester := range []struct {
				who     policy.Requester
				outcome string
			}{
				{policy.Requester{Service: daemonService}, policy.Automatic},
				{policy.Requester{Operator: "bob@example.com"}, policy.Deny},
			} {
				if decision, err := set.Evaluate(name, requester.who); err != nil || decision.Outcome != requester.outcome {
					t.Errorf("Evaluate(%s) for %+v = %+v, %v; want %s", name, requester.who, decision, err, requester.outcome)
				}
			}
		})
	}
}
