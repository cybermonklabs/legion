package policy_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/groups/groupstest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

// The fixture these answers were recorded over, written out here rather than taken from a shared
// helper: the recorder that ran on the release before the policy store wrote its own copy of the
// same inputs, so a helper either tree spelled differently could not move both sides at once.
const (
	preOwner    = "alice@example.com"
	preMember   = "bob@example.com"
	preOutsider = "carol@example.com"
	preGroup    = "engineering@example.com"
	preDotted   = "github.alice"
	preWord     = "github.alice.read"
	preApp      = "ALICE_APP"
	preProfile  = "ALICE_APP_READ"
)

// preConversionAnswer is one Set.Evaluate answer as the recorder wrote it. The error is its text,
// since a sentinel does not survive JSON.
type preConversionAnswer struct {
	Name      string `json:"name"`
	Principal string `json:"principal"`
	Outcome   string `json:"outcome"`
	Kind      string `json:"kind"`
	Approver  string `json:"approver"`
	Source    string `json:"source"`
	Reason    string `json:"reason"`
	Error     string `json:"error"`
}

// TestPreConversionAnswersMatchMain: the policy store changes no decision before the conversion.
// Before any conversion, this build's Set.Evaluate answers one access word of a dotted moved
// credential and one file profile of a moved credential, for the owner, a member of the requesters
// group and an outsider, exactly as the release before the policy store answered them, at
// c73d1b57245582eddd13dc3e556c12d2cd65c774. A test run on that tree recorded those answers and
// they are read here from testdata, so this is a comparison against another build and not against
// a restatement of this one.
//
// The answers are read at two lifetimes: the one second every evaluation before a request's
// lifetime bounds passes (requests' preLifetime) and a whole hour, a lifetime a grant of these
// names would really carry. Both must give the recorded answer, since the tag evaluator reads no
// lifetime, so that parameter changes nothing it decides.
//
// The recording is its own control for the access word: the word is served, with a real outcome
// and no error, so a build whose Profiles.withWords no longer derived it would answer
// ErrUnknownSecret here and differ. The file is required to exist and to hold answers that differ
// across principals, so a missing or flattened recording fails rather than passing vacuously.
func TestPreConversionAnswersMatchMain(t *testing.T) {
	t.Parallel()
	path := filepath.Join("testdata", "pre-conversion-answers.json")
	document, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the answers recorded from the earlier release: %v. Without them this proves nothing", err)
	}
	var want []preConversionAnswer
	if err := json.Unmarshal(document, &want); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	if len(want) != 6 {
		t.Fatalf("%s holds %d answers; want the six the recorder writes", path, len(want))
	}
	outcomes := map[string]map[string]bool{}
	for _, a := range want {
		if outcomes[a.Name] == nil {
			outcomes[a.Name] = map[string]bool{}
		}
		outcomes[a.Name][a.Outcome+"/"+a.Error] = true
	}
	for name, seen := range outcomes {
		if len(seen) < 2 {
			t.Fatalf("every recorded answer for %s is the same (%v); a recording that decided nothing compares equal whatever this build does", name, seen)
		}
	}

	dotted := policytest.TypeSecret(preDotted, preOwner, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp))
	dotted.Tags[policy.TagGitHubOwners] = "acme"
	dotted.Tags[policy.TagRequesters] = preOwner + " group:" + preGroup
	app := policytest.TypeSecret(preApp, preOwner, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp))
	app.Tags[policy.TagGitHubOwners] = "acme"
	app.Tags[policy.TagRequesters] = preOwner + " group:" + preGroup

	file := policytest.ProfilesFile(`{"name": "` + preProfile + `", "source": "` + preApp +
		`", "github": {"accounts": ["acme"], "permissions": {"metadata": "read"}}}`)
	directory := groupstest.New()
	directory.Set(preGroup, preOwner, preMember)

	loader := policytest.Loader(memory.New(dotted, app))
	loader.Profiles = policytest.Profiles(t, file)
	loader.Groups = directory
	current, err := policy.NewCurrent(t.Context(), loader, time.Hour)
	if err != nil {
		t.Fatalf("load this build's policy over the recorded fixture: %v", err)
	}
	set := current.Get()
	if set.CedarDecides(preWord) || set.CedarDecides(preProfile) {
		t.Fatalf("the policy store decides %s or %s; these answers are the ones before any conversion", preWord, preProfile)
	}
	operators := map[string]string{"owner": preOwner, "group-member": preMember, "outsider": preOutsider}
	lifetimes := map[string]policy.Lifetime{
		"the pre-evaluation second": {Seconds: 1},
		"an hour's grant":           {Seconds: 3600},
	}
	for _, expected := range want {
		operator, known := operators[expected.Principal]
		if !known {
			t.Fatalf("%s names the principal %q, which this fixture does not build", path, expected.Principal)
		}
		for label, lifetime := range lifetimes {
			d, err := set.Evaluate(expected.Name, policy.Requester{Person: true, Operator: operator}, lifetime)
			got := preConversionAnswer{
				Name: expected.Name, Principal: expected.Principal, Outcome: d.Outcome, Kind: d.Kind,
				Approver: d.Approver, Source: d.Source, Reason: d.Reason,
			}
			if err != nil {
				got.Error = err.Error()
			}
			if got != expected {
				t.Errorf("at %s, Evaluate(%s) for the %s answers %+v; the earlier release answered %+v", label, expected.Name, expected.Principal, got, expected)
			}
		}
	}
}
