package policy_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

// TestTagRefusedIsARefusalOfTheNamesTags: Set.TagRefusal, read on the set Current publishes,
// answers the load's refusal and true for a name refused for its tags: an admin tag, under an
// uppercase name and a dotted one, and a cap over 15 minutes on a judge-tier key; a judge-tier
// profile of a human-tier source; and a profile whose source the load refuses for its admin tag.
// It answers the zero Refusal and false for every other name: one served, one off the
// agent-secrets key, one waiting for its value, one the store does not hold, a source served only
// through its profiles, a profile whose source waits for its value or is not stored, and a profile
// that takes a stored secret's name.
func TestTagRefusedIsARefusalOfTheNamesTags(t *testing.T) {
	created := time.Now()
	waiting := func(s memory.Secret) memory.Secret {
		s.Value = ""
		s.Tags[secretstore.CreateLabel] = "0123456789abcdef0123456789abcdef"
		s.CreatedAt = &created
		return s
	}
	judged := func(name string, seconds int) memory.Secret {
		return policytest.Judged(policytest.Secret(name, appOwner, policy.TierHuman, "v1"), seconds, "")
	}
	admin, dottedAdmin, adminSource := judged("ADMIN_KEY", 900), judged("keys.ada", 900), policytest.Proxied(judged("ADMIN_SOURCE", 600), "example")
	for _, s := range []memory.Secret{admin, dottedAdmin, adminSource} {
		s.Tags[policy.TagAdmin] = policy.AdminTrue
	}
	off := judged("OFF_KEY", 900)
	off.OffKey = true
	humanSource := policytest.Proxied(policytest.Secret("HUMAN_SOURCE", appOwner, policy.TierHuman, "v1"), "example")
	humanSource.Tags[policy.TagGuidance], humanSource.Tags[policy.TagMaxGrant] = "grant the deployment", "10m"
	cur, _ := profiled(t, []memory.Secret{
		judged("SERVED_KEY", 900), admin, dottedAdmin, judged("CAP_KEY", 1800), off, waiting(judged("WAITING_KEY", 900)),
		humanSource, adminSource, waiting(policytest.Proxied(policytest.Secret("WAITING_SOURCE", appOwner, policy.TierAgent, "v1"), "example")),
		policytest.Secret("TAKEN_KEY", appOwner, policy.TierAgent, "v1"),
	},
		`{"name": "LOOSER_PROFILE", "source": "HUMAN_SOURCE", "tier": "judge"}`,
		`{"name": "TAKEN_KEY", "source": "HUMAN_SOURCE"}`,
		`{"name": "ADMIN_PROFILE", "source": "ADMIN_SOURCE"}`,
		`{"name": "WAITING_PROFILE", "source": "WAITING_SOURCE"}`,
		`{"name": "ABSENT_PROFILE", "source": "ABSENT_SOURCE"}`)
	set := cur.Get()
	for _, name := range []string{"WAITING_KEY", "WAITING_SOURCE"} {
		if _, waits := set.Pending[policytest.ID(name)]; !waits {
			t.Fatalf("the set holds %s as no secret waiting for its value; the rows of a wait read nothing", name)
		}
	}
	for _, c := range []struct {
		name string
		// served is whether set serves name; refused is the reason it refuses name for, a stored
		// secret's under its whole name in the store, or a profile's under profile:<name>.
		served  bool
		refused string
		profile bool
		want    bool
	}{
		{name: "SERVED_KEY", served: true},
		{name: "ADMIN_KEY", refused: policy.ReasonAdminTier, want: true},
		{name: "keys.ada", refused: policy.ReasonAdminTier, want: true},
		{name: "CAP_KEY", refused: policy.ReasonJudgeMaxGrantRequired, want: true},
		{name: "OFF_KEY", refused: policy.ReasonNotOnAgentSecretsKey},
		{name: "WAITING_KEY"},
		{name: "ABSENT_KEY"},
		{name: "HUMAN_SOURCE"},
		{name: "LOOSER_PROFILE", refused: policy.ReasonProfileLooser, profile: true, want: true},
		{name: "ADMIN_PROFILE", refused: policy.ReasonProfileSourceMissing, profile: true, want: true},
		{name: "WAITING_PROFILE", refused: policy.ReasonProfileSourceMissing, profile: true},
		{name: "ABSENT_PROFILE", refused: policy.ReasonProfileSourceMissing, profile: true},
		{name: "TAKEN_KEY", refused: policy.ReasonProfileNameTaken, profile: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, served := set.Secrets[c.name]
			key := policytest.ID(c.name)
			if c.profile {
				key = profileKey(c.name)
			}
			refusal := set.Refused[key]
			if served != c.served || refusal.Reason != c.refused {
				t.Fatalf("%s is served %t and refused %+v under %s; want served %t and refused %q, the state this row reads", c.name, served, refusal, key, c.served, c.refused)
			}
			got, ok := set.TagRefusal(c.name)
			if ok != c.want {
				t.Fatalf("TagRefusal(%s) = %+v, %t; want %t", c.name, got, ok, c.want)
			}
			if c.want && got != refusal {
				t.Errorf("TagRefusal(%s) = %+v; want %+v", c.name, got, refusal)
			}
			if !c.want && got != (policy.Refusal{}) {
				t.Errorf("TagRefusal(%s) = %+v, false; want the zero Refusal", c.name, got)
			}
		})
	}
}
