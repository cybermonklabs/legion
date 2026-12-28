package policy_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
)

// TestASecretStoredUnderAProfilesNameIsRefusedByName: Ada's App has three profiles beside its own, and
// Carol then stores a secret under the name of two of them. The profiles keep their names, so neither
// secret is served. The one that never gave its name up is refused by its own id, with its owner, so
// that Carol can read why. The other is superseded by Ada's App and is no fault. The third profile's
// name is no secret's, and nothing is refused for it.
//
// Its control is the source mutant policy-taken-secret-not-refused.
func TestASecretStoredUnderAProfilesNameIsRefusedByName(t *testing.T) {
	t.Parallel()
	const carol, taken, given, free = "carol@example.com", "CAROL_KEY", "CAROL_OLD_KEY", "FREE_READ"
	r, _ := redirectRig(t)
	for _, name := range []string{taken, given, free} {
		putProfileLike(t, r, name, false)
	}
	r.secrets.Put(policytest.Secret(taken, carol, policy.TierAgent, "a-value"))
	superseded := policytest.Secret(given, carol, policy.TierAgent, "a-value")
	superseded.Tags[policy.TagSupersededBy] = convertedApp
	r.secrets.Put(superseded)

	set := storeBroker(t, r, redirectProfiles(t)).Get()
	app, served := set.Secrets[convertedApp]
	if !served {
		t.Fatalf("%s is not served; the test rests on it", convertedApp)
	}
	for _, name := range []string{taken, given, free} {
		if secret, served := set.Secrets[name]; !served || secret.Source != app.Source {
			t.Errorf("%s is served from %q (%t); want the profile of %s, which had the name first", name, secret.Source, served, convertedApp)
		}
	}
	if refusal := set.Refused[policytest.ID(taken)]; refusal.Reason != policy.ReasonProfileNameTaken || refusal.Owner != carol {
		t.Errorf("the secret %s is refused %+v; want %s, with its owner %s", taken, refusal, policy.ReasonProfileNameTaken, carol)
	}
	for _, name := range []string{given, free, convertedApp} {
		if refusal, refused := set.Refused[policytest.ID(name)]; refused {
			t.Errorf("%s is refused %+v; want no refusal", name, refusal)
		}
	}
}

// TestAnEntryWrittenUnderAProfilesNameIsRefusedByName: Ada's App has two profiles beside its own, and a
// later profiles file has an entry under each of their names. One entry reads Carol's secret. The profile
// keeps the name, so the entry is refused by its key, with Carol as its owner, since she owns what it would
// have served. The other entry names no source, so it is Carol's secret of that same name: that is one
// refusal, by the secret's own id, and not two for one fault. Both entries are behind a kind: the file's own
// rule refuses an entry of a plain secret behind none, and its source with it, whatever its name.
//
// Its control is the source mutant policy-taken-entry-not-refused.
func TestAnEntryWrittenUnderAProfilesNameIsRefusedByName(t *testing.T) {
	t.Parallel()
	const carol, source, entry, own = "carol@example.com", "CAROL_KEY", "CAROL_READ", "CAROL_OWN_KEY"
	r, _ := redirectRig(t)
	for _, name := range []string{entry, own} {
		putProfileLike(t, r, name, false)
	}
	for _, name := range []string{source, own} {
		r.secrets.Put(policytest.Secret(name, carol, policy.TierAgent, "a-value"))
	}

	set := storeBroker(t, r, converting(t, 3, policytest.AppProfile(convertedApp)+", "+policytest.AppProfile(secondApp)+
		`, {"name": "`+entry+`", "source": "`+source+`", "tier": "human", "proxy": "github"}, {"name": "`+own+`", "tier": "human", "proxy": "github"}`, convertedApp, secondApp)).Get()
	app, served := set.Secrets[convertedApp]
	if !served {
		t.Fatalf("%s is not served; the test rests on it", convertedApp)
	}
	for _, name := range []string{entry, own} {
		if secret, served := set.Secrets[name]; !served || secret.Source != app.Source {
			t.Errorf("%s is served from %q (%t); want the profile of %s, which had the name first", name, secret.Source, served, convertedApp)
		}
	}
	for _, key := range []string{profileKey(entry), policytest.ID(own)} {
		if refusal := set.Refused[key]; refusal.Reason != policy.ReasonProfileNameTaken || refusal.Owner != carol {
			t.Errorf("%s is refused %+v; want %s, with its owner %s", key, refusal, policy.ReasonProfileNameTaken, carol)
		}
	}
	for _, key := range []string{profileKey(own), policytest.ID(entry), policytest.ID(source), policytest.ID(convertedApp)} {
		if refusal, refused := set.Refused[key]; refused {
			t.Errorf("%s is refused %+v; want no refusal", key, refusal)
		}
	}
}
