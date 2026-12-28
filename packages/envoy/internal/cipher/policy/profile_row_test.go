package policy_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

// checkedCredential is the credential row a checked profile row belongs to, at tier.
func checkedCredential(tier string) policyrev.CredentialRow {
	return policyrev.CredentialRow{
		Name: "APP", StoreID: policytest.Source("APP"),
		Attributes: policyrev.CredentialAttributes{
			Kind: policy.TypeGitHubApp, Owner: "ada@example.com", Tier: tier, Accounts: []string{"acme"},
			AppID: "123", Legacy: map[string]string{policy.TagType: policy.TypeGitHubApp},
		},
	}
}

// checkedRow is a profile row of that credential at tier, with permissions as its GitHub scope.
func checkedRow(t *testing.T, tier string, permissions map[string]string) policyrev.ProfileRow {
	t.Helper()
	github, err := json.Marshal(policy.GitHubBlock{Accounts: []string{"acme"}, Permissions: permissions, Value: "token"})
	if err != nil {
		t.Fatal(err)
	}
	return policyrev.ProfileRow{Name: "APP_READ", Credential: "APP", GitHub: github, Tier: tier}
}

// TestCheckProfileRowHoldsARowToTheFilesRules: the check the checked write path runs over a
// profile row before it commits (policy.CheckProfileRow) answers no fault for a row the policy
// store can serve, and the first fault for one it cannot — running, over a row, what
// Profiles.serve runs over a file entry.
//
// Each refused case is the control of one check this must not skip: a GitHub scope whose
// permission is no permission of GitHub's is caught only by the block's own check, which a row
// reaches through no file parser; and an agent tier on a human-tier credential is caught only by
// looser, which is what stops a profile widening what its credential allows. A CheckProfileRow
// that leaves either out answers no fault there and fails this test.
func TestCheckProfileRowHoldsARowToTheFilesRules(t *testing.T) {
	t.Parallel()
	kinds := policytest.Profiles(t, policytest.KindsFile())
	readable := map[string]string{"metadata": "read"}
	if fault := policy.CheckProfileRow(checkedRow(t, "", readable), checkedCredential(policy.TierAgent), kinds, 0); fault.Reason != "" {
		t.Fatalf("CheckProfileRow of a servable row = %+v; want no fault, which every other case here is weighed against", fault)
	}
	unknown := policy.CheckProfileRow(checkedRow(t, "", map[string]string{"metadata": "read", "Contents": "read"}), checkedCredential(policy.TierAgent), kinds, 0)
	if unknown.Reason != policy.ReasonProfileBlockInvalid {
		t.Errorf("CheckProfileRow of a row naming the permission Contents = %+v; want %s: no permission of GitHub's is spelt that way, and no parser reads a row", unknown, policy.ReasonProfileBlockInvalid)
	}
	looser := policy.CheckProfileRow(checkedRow(t, policy.TierAgent, readable), checkedCredential(policy.TierHuman), kinds, 0)
	if looser.Reason != policy.ReasonProfileLooser {
		t.Errorf("CheckProfileRow of an agent-tier row of a human-tier credential = %+v; want %s: a profile never widens what its credential allows", looser, policy.ReasonProfileLooser)
	}
	outside, err := json.Marshal(policy.GitHubBlock{Accounts: []string{"other"}, Permissions: readable, Value: "token"})
	if err != nil {
		t.Fatal(err)
	}
	row := checkedRow(t, "", readable)
	row.GitHub = outside
	if fault := policy.CheckProfileRow(row, checkedCredential(policy.TierAgent), kinds, 0); fault.Reason != policy.ReasonProfileBlockMismatch {
		t.Errorf("CheckProfileRow of a row on an account its credential does not hold = %+v; want %s", fault, policy.ReasonProfileBlockMismatch)
	}
}

// TestAProfileRowOfTheCredentialsOwnNameIsServed: after the conversion, a credential whose
// profile row carries its own name is served by that name — the shape of an uppercase App's
// profile — and a credential no profile row names is served to nobody, as a bare App credential
// always was, naming the profiles that do serve it.
//
// Both credentials are converted by the real converter from a profiles file that serves one by
// its own name and the other only through a profile of another name, so the rows are the rows a
// conversion of those inputs leaves rather than rows written here.
//
// Its control is the mutant policy/testdata/mutants/policy-credential-name-never-served.patch,
// which deletes every credential name from the served set whether a profile row holds it or not:
// under it the own-name credential is served to nobody, and to no refusal either, and this test
// fails.
func TestAProfileRowOfTheCredentialsOwnNameIsServed(t *testing.T) {
	t.Parallel()
	const bareProfile = "BARE_READ"
	r := newRevisionRig(t)
	for _, name := range []string{convertedApp, secondApp} {
		r.secrets.Put(policytest.TypeSecret(name, "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
	}
	file := policytest.AppProfile(convertedApp) + `, {"name": "` + bareProfile + `", "source": "` + secondApp +
		`", "github": {"accounts": ["acme", "ada"], "permissions": {"metadata": "read"}}}`
	if _, err := r.start(withProfiles(r.loader, generation(t, 1, file))); err != nil {
		t.Fatalf("the load before the conversion: %v", err)
	}
	set := storeBroker(t, r, converting(t, 2, file, convertedApp, secondApp)).Get()
	if _, served := set.Secrets[convertedApp]; !served {
		t.Fatalf("%s is served to nobody after the conversion; its profile row carries its own name, which is how every uppercase App the broker releases is served", convertedApp)
	}
	if refusal, refused := set.Refused[policytest.ID(convertedApp)]; refused {
		t.Errorf("%s is refused %+v by its own id; a credential the policy store serves carries no refusal", convertedApp, refusal)
	}
	if _, served := set.Secrets[secondApp]; served {
		t.Errorf("%s is served by its own name; a credential no profile row names is served to nobody", secondApp)
	}
	_, err := set.Evaluate(secondApp, policy.Requester{Person: true, Operator: "ada@example.com"}, policy.Lifetime{Seconds: 60})
	if !errors.Is(err, policy.ErrServedOnlyAsProfiles) || !strings.Contains(err.Error(), bareProfile) {
		t.Errorf("Evaluate(%s) = %v; want ErrServedOnlyAsProfiles naming %s, the profile that serves it", secondApp, err, bareProfile)
	}
}
