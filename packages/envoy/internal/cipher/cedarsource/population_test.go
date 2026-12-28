package cedarsource

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policygate"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

// TestConvertRefusesEachFault takes one deployment that converts and gives it one fault at a time,
// each of which alone must refuse the conversion, by name, before the comparison runs. The two
// deployments without a fault, one with an App and one that states it has none, are the controls:
// each converts, so every refusal is its fault's.
//
// What a store lists is the whole of what a broker knows of it, so an App that is not listed, a
// secret whose type the listing does not give and a listing with nothing in it are faults, and never
// a deployment with fewer Apps.
func TestConvertRefusesEachFault(t *testing.T) {
	t.Parallel()
	const other = "OTHER_APP"
	app := func(name string) memory.Secret {
		return policytest.TypeSecret(name, sourceOwner, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp))
	}
	plain := policytest.Secret("KEY", sourceOwner, policy.TierAgent, "value")
	untagged := policytest.Secret("UNTAGGED", sourceOwner, policy.TierAgent, "value")
	untagged.Tags = nil
	unknown := policytest.TypeSecret("NEWER", sourceOwner, policy.TierAgent, "type-of-a-later-release", "value")
	waiting := policytest.TypeSecret(activationApp, sourceOwner, policy.TierAgent, policy.TypeGitHubApp, "")
	garbled := policytest.TypeSecret(activationApp, sourceOwner, policy.TierAgent, policy.TypeGitHubApp, "not an App's value")
	sourceOf := func(secret memory.Secret) string {
		return policy.TypeSource(secret.Tags[policy.TagType], memory.Source(secret.Name))
	}

	withApp := func(*Source, *Evidence) {}
	for _, c := range []struct {
		what   string
		stored []memory.Secret
		file   string
		change func(*Source, *Evidence)
		// says is what the refusal must hold, and "" is a deployment that converts.
		says []string
	}{
		{"the deployment with one App", []memory.Secret{app(activationApp), plain}, convertingFile(activationApp), withApp, nil},
		{"the deployment that states it has no App", []memory.Secret{plain}, convertingFile(), withApp, nil},

		{"a listing with nothing in it", nil, convertingFile(), withApp, []string{"lists no secret at all"}},
		{"a secret listed with no tag", []memory.Secret{plain, untagged}, convertingFile(), withApp, []string{"UNTAGGED", "does not say what type it is"}},
		{"a secret of a type this broker does not know", []memory.Secret{plain, unknown}, convertingFile(), withApp, []string{"NEWER", "does not say what type it is"}},
		{"a stored App an empty list leaves out", []memory.Secret{plain, app(other)}, convertingFile(), withApp, []string{other, "policy_store does not name it"}},
		{"a stored App the list leaves out", []memory.Secret{app(activationApp), app(other)}, convertingFile(activationApp), withApp, []string{other, "policy_store does not name it"}},
		{"a named App the store does not list", []memory.Secret{plain}, convertingFile(activationApp), withApp, []string{activationApp, "lists no such secret"}},
		{"a named secret that is no App", []memory.Secret{app(activationApp), plain},
			policytest.PolicyStore(policytest.ProfilesFile(policytest.AppProfile(activationApp)), activationApp, "KEY"), withApp, []string{"KEY", "it is no GitHub App"}},
		{"a named App no profile serves", []memory.Secret{app(activationApp), app(other)},
			policytest.PolicyStore(policytest.ProfilesFile(policytest.AppProfile(activationApp)), activationApp, other), withApp, []string{other, "does not serve it"}},
		{"a named App with no value yet", []memory.Secret{waiting, plain}, convertingFile(activationApp), withApp, []string{activationApp, "does not serve it"}},
		{"a named App whose value is no App's", []memory.Secret{garbled, plain}, convertingFile(activationApp), withApp, []string{activationApp, "is not a GitHub App credential's"}},

		{"a profile of an App the list leaves out", []memory.Secret{plain},
			policytest.PolicyStore(policytest.ProfilesFile(policytest.AppProfile(other))), withApp, []string{other, "the profile " + other}},
		{"an App-operations setting", []memory.Secret{plain}, convertingFile(), func(s *Source, _ *Evidence) {
			s.Legacy.AppOperations = map[string]config.AppOperationBinding{"dispatch": {Source: other, AppID: "1"}}
		}, []string{other, "BROKER_GITHUB_APP_OPERATIONS"}},
		{"an App-repositories setting beside no App", []memory.Secret{plain}, convertingFile(), func(s *Source, _ *Evidence) {
			s.Legacy.Repositories = map[string][]string{"ns:dispatch": {"acme/widgets"}}
		}, []string{"ns:dispatch", "BROKER_GITHUB_APP_REPOSITORIES"}},
		{"a github_app field setting", []memory.Secret{plain}, convertingFile(), func(s *Source, _ *Evidence) {
			s.Legacy.FieldSecrets = []string{other}
		}, []string{other, "BROKER_GITHUB_APP_FIELD_SECRETS"}},
		{"a signing-key setting", []memory.Secret{plain}, convertingFile(), func(s *Source, _ *Evidence) {
			s.KMSApps = []string{other}
		}, []string{other, "BROKER_KMS_APP_SECRETS"}},
		{"a live grant of a deleted App", []memory.Secret{plain}, convertingFile(), func(_ *Source, e *Evidence) {
			e.Apps = []AppReference{{Source: sourceOf(app(other)), Where: "a live grant of " + other}}
		}, []string{"a live grant of " + other}},
		{"a waiting request beside a list that leaves its App out", []memory.Secret{app(activationApp), plain}, convertingFile(activationApp), func(_ *Source, e *Evidence) {
			e.Apps = []AppReference{{Source: sourceOf(app(other)), Where: "a waiting request for " + other}}
		}, []string{"a waiting request for " + other}},
	} {
		t.Run(c.what, func(t *testing.T) {
			t.Parallel()
			owners := map[string]string{}
			for _, name := range policytest.Profiles(t, c.file).ConvertedApps() {
				if name != "KEY" {
					owners[name] = sourceOwner
				}
			}
			var evidence Evidence
			secrets := memory.New(c.stored...)
			source, raw, gated := activationSource(t, secrets, c.file, owners, evidence, policygate.Report{})
			c.change(source, &evidence)
			source.Evidence = func(context.Context) (Evidence, error) { return evidence, nil }
			change, err := source.Convert(t.Context(), raw)
			if c.says == nil {
				if err != nil || change == nil || len(*gated) != 1 {
					t.Fatalf("Convert = %+v, %v, with the comparison run %d times; want it to convert, or no refusal below is its fault's", change, err, len(*gated))
				}
				return
			}
			if !errors.Is(err, ErrConversionRefused) || change != nil || len(*gated) != 0 {
				t.Fatalf("Convert = %+v, %v, with the comparison run %d times; want ErrConversionRefused before any comparison", change, err, len(*gated))
			}
			for _, says := range c.says {
				if !strings.Contains(err.Error(), says) {
					t.Errorf("the refusal %q does not say %q", err, says)
				}
			}
		})
	}
}

// TestConvertNamesEveryFaultAtOnce: one refusal names each fault of the population and the error of the
// owner table's reader, so an operator corrects the file and the settings once. The boot answers a missing
// persons setting through that reader (cmd/cipherd policySource), which is why that is its error here; that
// the boot joins it with a table it cannot read is TestBootRefusesWithoutGatePersons's to show.
func TestConvertNamesEveryFaultAtOnce(t *testing.T) {
	t.Parallel()
	secrets := memory.New(policytest.TypeSecret("STORED_APP", sourceOwner, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
	source, raw := conversionSource(t, secrets, policytest.PolicyStore(policytest.ProfilesFile(), "ABSENT_APP"),
		func() (map[string]string, error) { return nil, config.ErrGatePersonsUnset })
	source.KMSApps = []string{"SIGNING_APP"}
	before := secrets.Calls("read")
	_, err := source.Convert(t.Context(), raw)
	if !errors.Is(err, config.ErrGatePersonsUnset) || !errors.Is(err, ErrConversionRefused) {
		t.Fatalf("Convert = %v; want one refusal that holds the owner table reader's own error", err)
	}
	for _, says := range []string{"STORED_APP", "ABSENT_APP", "SIGNING_APP"} {
		if !strings.Contains(err.Error(), says) {
			t.Errorf("the refusal %q does not name %s", err, says)
		}
	}
	if read := secrets.Calls("read") - before; read != 0 {
		t.Errorf("the refused conversion read %d stored values; it refuses before any App's private key", read)
	}
}

// TestARecordOfAMovedStoreNamesItsApp: a record made before the store moved to another prefix names
// the App by the place it had there, and still names an App of the list. A record of a secret of
// another type names none. The control is the first record with no move configured, which is then a
// record of an App nobody lists, and the refusal says so of that record.
func TestARecordOfAMovedStoreNamesItsApp(t *testing.T) {
	t.Parallel()
	const moved = "memory:before/the-move/"
	recorded := []AppReference{
		{Source: policy.TypeSource(policy.TypeGitHubApp, moved+strings.TrimPrefix(policytest.ID(activationApp), policytest.Prefix)), Where: "a live grant of " + activationApp},
		{Source: memory.Source(policytest.ID("KEY")), Where: "a live grant of KEY"},
	}
	for _, c := range []struct {
		second   string
		converts bool
	}{{moved, true}, {"", false}} {
		source, raw, _ := activationSource(t, activationSecrets(), convertingFile(activationApp),
			map[string]string{activationApp: sourceOwner}, Evidence{Apps: recorded}, policygate.Report{})
		source.Configuration.SourcePrefix = memory.Source(policytest.Prefix)
		source.Configuration.SecondSourcePrefix = c.second
		_, err := source.Convert(t.Context(), raw)
		if converts := err == nil; converts != c.converts {
			t.Errorf("Convert with the second prefix %q = %v; want it to convert: %t", c.second, err, c.converts)
		}
		if !c.converts && (!errors.Is(err, ErrConversionRefused) || !strings.Contains(fmt.Sprint(err), "a live grant of "+activationApp)) {
			t.Errorf("Convert with no second prefix = %v; want it refused for the grant of %s, which then names no App of the list", err, activationApp)
		}
		if err != nil && strings.Contains(err.Error(), "a live grant of KEY") {
			t.Errorf("a grant of a plain secret was counted as one of a GitHub App: %v", err)
		}
	}
}

// TestThePlantedAppIsReported: the check's own control finds its plant beside whatever the store
// holds, an App of the plant's own name among it, and takes a name that is not there.
func TestThePlantedAppIsReported(t *testing.T) {
	t.Parallel()
	stored := func(names ...string) population {
		var p population
		for _, name := range names {
			p.named = append(p.named, name)
			p.listed = append(p.listed, policy.ListedSecret{Name: name, App: true})
		}
		return p
	}
	for _, p := range []population{stored(), stored(activationApp), stored("POLICY_STORE_CONTROL_APP")} {
		if !p.catchesPlant(policytest.Prefix) {
			t.Errorf("the check of a store that holds %v did not report the App planted in it", p.named)
		}
		if faults := fmt.Sprint(p.faults()); strings.Contains(faults, "policy_store does not name it") {
			t.Errorf("the check of a store that holds %v reports an App nobody planted: %s", p.named, faults)
		}
	}
}
