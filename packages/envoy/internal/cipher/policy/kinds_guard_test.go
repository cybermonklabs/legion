package policy_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/memory"
)

const guardOwner = "carol@example.com"

type guardSecretCase struct {
	name, owner, tier, requesters, secretType string
	tags                                      map[string]string
}

func checkGuardedSecrets(t *testing.T, guard string, projects bool, rows []guardSecretCase) *policy.Set {
	t.Helper()
	if record.ValidService(guard) {
		t.Fatalf("the guard %q is a valid service name", guard)
	}
	var fixtures []memory.Secret
	for _, row := range rows {
		for _, guarded := range []bool{true, false} {
			name := "BARE_" + row.name
			if guarded {
				name = "GUARDED_" + row.name
			}
			s := policytest.Secret(name, row.owner, row.tier, "v")
			if row.secretType != "" {
				s = policytest.TypeSecret(name, row.owner, row.tier, row.secretType, policytest.TypeValue(row.secretType))
			}
			for key, value := range row.tags {
				s.Tags[key] = value
			}
			delete(s.Tags, policy.TagRequesters)
			switch {
			case guarded && row.requesters != "":
				s.Tags[policy.TagRequesters] = row.requesters + " " + guard
			case guarded:
				s.Tags[policy.TagRequesters] = guard
			case row.requesters != "":
				s.Tags[policy.TagRequesters] = row.requesters
			}
			fixtures = append(fixtures, s)
		}
	}
	loader := policytest.Loader(memory.New(fixtures...))
	loader.Configuration.ProjectChecks = projects
	if !projects {
		loader.Profiles = policytest.Profiles(t, policytest.KindsFile())
	}
	set, err := loader.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		name, bare := "GUARDED_"+row.name, "BARE_"+row.name
		got, served := set.Secrets[name]
		twin, twinServed := set.Secrets[bare]
		if !served || !twinServed {
			t.Fatalf("%s served %t, %s served %t; want both served: %+v", name, served, bare, twinServed, set.Refused)
		}
		if got.Requesters != row.requesters || got.Proxy != row.tags[policy.TagProxy] {
			t.Errorf("%s loaded with requesters %q behind kind %q; want %q behind %q", name, got.Requesters, got.Proxy, row.requesters, row.tags[policy.TagProxy])
		}
		got.Name, got.Source = twin.Name, twin.Source
		if got != twin {
			t.Errorf("%s loaded as %+v, %s as %+v; want them equal but for the name", name, got, bare, twin)
		}
	}
	return set
}

// TestBothGuardsAreTakenOutOfTheRequesters: a secret of a private project behind a kind carries
// both guards, as `agent-secrets secret` writes them (WithGuards(list, true, true)), and this
// broker serves it with its list alone, as it serves the same secret with neither; a tag holding
// the two guards and no list is no list. The broker before the kinds refused the kinds guard (the
// golden), and the broker before the project tags the project one, so either refuses it.
func TestBothGuardsAreTakenOutOfTheRequesters(t *testing.T) {
	t.Run("project guard in stored policy", checkProjectRequesterGuard)
	t.Run("kinds guard in stored policy", func(t *testing.T) {
		checkGuardedSecrets(t, "rollback-guard:kinds", false, []guardSecretCase{
			{name: "STORED", owner: policy.OwnerShared, tier: policy.TierAgent, tags: map[string]string{policy.TagProxy: "slack"}},
			{name: "LISTED", owner: guardOwner, tier: policy.TierHuman, requesters: guardOwner,
				tags: map[string]string{policy.TagProxy: "github"}},
			{name: "ADMIN", owner: guardOwner, tier: policy.TierHuman, requesters: guardOwner,
				tags: map[string]string{policy.TagProxy: "github", policy.TagAdmin: policy.AdminTrue, policy.TagMaxGrant: "1h"}},
			{name: "NARROWED", owner: policy.OwnerShared, tier: policy.TierAgent,
				tags: map[string]string{policy.TagProxy: "github", policy.TagProxyNarrowed: "true"}},
			{name: "APP", owner: policy.OwnerShared, tier: policy.TierAgent, secretType: policy.TypeGitHubApp,
				tags: map[string]string{policy.TagProxy: "github"}},
			{name: "FEDERATION", owner: guardOwner, tier: policy.TierHuman, requesters: guardOwner, secretType: policy.TypeAnthropicFederation,
				tags: map[string]string{policy.TagProxy: "anthropic", policy.TagAdmin: policy.AdminTrue, policy.TagMaxGrant: "1h"}},
		})
	})
	secret := func(name, requesters string) memory.Secret {
		s := policytest.Proxied(policytest.Secret(name, guardOwner, policy.TierHuman, "v"), "github")
		s.Tags[policy.TagProject] = "PRIV"
		if requesters != "" {
			s.Tags[policy.TagRequesters] = requesters
		}
		return s
	}
	both := policy.WithGuards(guardOwner, true, true)
	if both != guardOwner+" "+policy.RequestersRollbackGuard+" "+policy.KindsRollbackGuard {
		t.Fatalf("WithGuards(%q, true, true) = %q; want the list, the project guard, then the kinds guard", guardOwner, both)
	}
	loader := policytest.Loader(memory.New(
		secret("BOTH_LISTED", both), secret("NONE_LISTED", guardOwner),
		secret("BOTH_ALONE", policy.WithGuards("", true, true)), secret("NONE_ALONE", ""),
	))
	loader.Configuration.ProjectChecks = true
	loader.Profiles = policytest.Profiles(t, policytest.KindsFile())
	set, err := loader.Load(t.Context())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	for guarded, bare := range map[string]string{"BOTH_LISTED": "NONE_LISTED", "BOTH_ALONE": "NONE_ALONE"} {
		got, served := set.Secrets[guarded]
		twin, twinServed := set.Secrets[bare]
		if !served || !twinServed {
			t.Fatalf("%s served %t, %s served %t; want both served: %+v", guarded, served, bare, twinServed, set.Refused)
		}
		got.Name, got.Source = twin.Name, twin.Source
		if got != twin {
			t.Errorf("%s loaded as %+v, %s as %+v; want them equal but for the name: neither guard is a requester", guarded, got, bare, twin)
		}
	}
}
