package policygate

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/cedarconvert"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

func TestPolicyGateSummaryIsCanonicalAndReportsUnknown(t *testing.T) {
	r := Report{Sources: map[string]Count{"z": 1, "a": 2}, Unknown: []string{"persons group people@example.com"}}
	if got := r.ExitCode(); got != 3 {
		t.Fatalf("exit = %d, want 3", got)
	}
	b, err := r.Summary()
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(b, &decoded); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(b, []byte(`"sources":{"a":2,"z":1}`)) || bytes.ContainsRune(b, '\n') || !strings.Contains(string(b), `"unknown":["persons group people@example.com"]`) {
		t.Fatalf("summary lost source evidence or is not canonical: %s", b)
	}
	r.AllowUnknown = true
	if got := r.ExitCode(); got != 0 {
		t.Fatalf("exit = %d, want 0 for a report without stored decisions or live grants", got)
	}
	r.Controls = []ControlResult{{Name: "negative control", Caught: false}}
	if got := r.ExitCode(); got != 1 {
		t.Fatalf("exit = %d, want 1 for a missed control", got)
	}
}

func TestPolicyGateRecordsOutsidersCoverProjects(t *testing.T) {
	in := Inputs{
		Inputs: cedarconvert.Inputs{Set: policy.NewSet(nil)},
		Projects: func(_ context.Context, r policy.Requester, keys []string) (policy.Requester, error) {
			if !slices.Equal(keys, []string{"PRIVATE"}) {
				t.Fatalf("project-state lookup = %v", keys)
			}
			r.ProjectStates = map[string]policy.ProjectState{"PRIVATE": policy.ProjectPrivate}
			return r, nil
		},
	}
	rows := policyrev.Rows{Credentials: []policyrev.CredentialRow{{Name: "APP", Attributes: policyrev.CredentialAttributes{Project: "PRIVATE"}}}}
	r := Report{Sources: map[string]Count{}}
	got := gatePrincipals(context.Background(), in, rows, &r)
	// Both the grant's project and the private-channel marker are independent policy inputs.
	var combinations [2][2][2]bool
	var restricted bool
	for _, p := range got {
		if p.Restricted {
			restricted = true
			continue
		}
		if p.Service != "" {
			continue
		}
		combinations[asIndex(p.Person)][asIndex(slices.Contains(p.Projects, "PRIVATE"))][asIndex(p.ListsPrivate())] = true
	}
	want := [2][2][2]bool{{{true, true}, {true, true}}, {{true, true}, {true, true}}}
	if combinations != want || !restricted || len(r.Unknown) != 0 {
		t.Fatalf("project combinations = %v, restricted = %t, unknown = %v", combinations, restricted, r.Unknown)
	}
}

func TestPolicyGateAppliesTheServingProfilesWithoutReplacingSources(t *testing.T) {
	const name = "github.example.widgets"
	const value = `{"app_id":"321","kms_key_version":"projects/example/locations/global/keyRings/apps/cryptoKeys/github/cryptoKeyVersions/1"}`
	store := memory.New()
	secret := policytest.Secret(name, decisionOwner, policy.TierAgent, value)
	secret.Tags[policy.TagType] = policy.TypeGitHubAppKMS
	secret.Tags[policy.TagGitHubOwners] = "acme"
	store.Put(secret)
	loader := policytest.Loader(store)
	loader.Profiles = policytest.Profiles(t, policytest.Declaring(policytest.ProfilesFile(), "example"))
	base, err := loader.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	got := loader.ApplyProfiles(base)
	current, err := policy.NewCurrent(t.Context(), loader, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Secrets) != 5 || !reflect.DeepEqual(got.Secrets, current.Get().Secrets) {
		t.Fatalf("gate profiles = %v, serving profiles = %v", got.Secrets, current.Get().Secrets)
	}
	if _, ok := base.Secrets[name]; !ok || len(base.Secrets) != 1 {
		t.Fatalf("applying profiles destroyed raw sources: %v", base.Secrets)
	}
}

func TestPolicyGateRejectsOwnerlessAppSources(t *testing.T) {
	const missingApp, sharedApp = "MISSING_OWNER_APP", "SHARED_OWNER_APP"
	in := decisionFixture(t, decisionService, policy.TierAgent, nil, policytest.ProfilesFile(decisionHumanProfile))
	in.Sources[missingApp] = policy.Secret{Name: missingApp, Source: policy.TypeSource(policy.TypeGitHubApp, missingApp)}
	in.Sources[sharedApp] = policy.Secret{Name: sharedApp, Source: policy.TypeSource(policy.TypeGitHubAppKMS, sharedApp), Owner: policy.OwnerShared}
	in.AllowUnknown = true

	report, err := Run(t.Context(), in, true)
	if err != nil {
		t.Fatal(err)
	}
	if report.ExitCode() != 3 || report.AllowUnknown {
		t.Fatalf("ownerless Apps must block the gate even with AllowUnknown: %+v", report)
	}
	var names []string
	for _, line := range report.Unknown {
		name, reason, ok := strings.Cut(line, ": ")
		if !ok || reason == "" {
			t.Fatalf("missing owner refusal reason: %q", line)
		}
		names = append(names, name)
	}
	if !slices.Equal(names, []string{decisionApp, missingApp, sharedApp}) {
		t.Fatalf("owner refusals = %v, want %s, %s, and %s", report.Unknown, decisionApp, missingApp, sharedApp)
	}
	if len(report.Sources) != 0 || len(report.Differences) != 0 || len(report.Multiple) != 0 || len(report.Controls) != 0 {
		t.Fatalf("the gate counted or compared cases after refusing owners: %+v", report)
	}
}

func asIndex(b bool) int {
	if b {
		return 1
	}
	return 0
}
