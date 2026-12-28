package policy_test

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

// convertedProfileRow is the profile row the github-apps conversion writes for a GitHub profile
// the profiles file served behind the github kind, over accounts.
func convertedProfileRow(t *testing.T, accounts ...string) (policyrev.ProfileRow, policyrev.CredentialAttributes) {
	t.Helper()
	github, err := json.Marshal(policy.GitHubBlock{Accounts: accounts, Permissions: map[string]string{"metadata": "read"}, Value: "token"})
	if err != nil {
		t.Fatal(err)
	}
	attributes := policyrev.CredentialAttributes{
		Kind: policy.TypeGitHubApp, Owner: "ada@example.com", Tier: policy.TierAgent, Accounts: accounts,
		AppID: "123", Proxied: true, Legacy: map[string]string{policy.TagType: policy.TypeGitHubApp, policy.TagProxy: "github"},
	}
	return policyrev.ProfileRow{Name: "APP_READ", Credential: "APP", GitHub: github, ProxyKind: "github"}, attributes
}

// TestConvertedProfileKeepsItsRecordedFingerprint: a profile row that carries the fingerprint the
// profiles file served its profile with, beside the hash of the inputs the conversion wrote the
// row from, is served that recorded fingerprint, so an equivalent conversion ends none of its live
// grants; a row whose inputs no longer hash to the recorded content is served its own fingerprint,
// so a real narrowing still ends the grants decided under what it replaced.
//
// Its control is the mutant policy/testdata/mutants/policy-row-fingerprint-not-carried.patch,
// which makes the recorded fingerprint unreachable: under it the first comparison below reads the
// row's own fingerprint and this test fails.
func TestConvertedProfileKeepsItsRecordedFingerprint(t *testing.T) {
	t.Parallel()
	kinds := policytest.Profiles(t, policytest.KindsFile())
	row, attributes := convertedProfileRow(t, "acme")
	own, err := policy.ProfileFingerprint(row, attributes, kinds, 0)
	if err != nil || own == "" {
		t.Fatalf("ProfileFingerprint of a row with no recorded pair = %q, %v; want the profile's own fingerprint", own, err)
	}
	content, err := policy.ProfileContent(row, attributes, kinds, 0)
	if err != nil {
		t.Fatal(err)
	}
	const recorded = "7c3f1b2a9d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8"
	if recorded == own {
		t.Fatalf("the fixture's recorded fingerprint is the row's own %s; the test rests on the two differing", own)
	}
	carried := row
	carried.ConvertedDigest, carried.ConvertedContent = recorded, content
	got, err := policy.ProfileFingerprint(carried, attributes, kinds, 0)
	if err != nil || got != recorded {
		t.Fatalf("ProfileFingerprint of the converted row = %q, %v; want the recorded %s, which every live grant of it holds", got, err, recorded)
	}
	narrowed, _ := convertedProfileRow(t, "other")
	narrowed.ConvertedDigest, narrowed.ConvertedContent = recorded, content
	moved, err := policy.ProfileFingerprint(narrowed, attributes, kinds, 0)
	if err != nil || moved == recorded {
		t.Fatalf("ProfileFingerprint of the narrowed row = %q, %v; want its own fingerprint: a real change ends the grants decided under what it replaced", moved, err)
	}
	half := carried
	half.ConvertedContent = ""
	if got, err := policy.ProfileFingerprint(half, attributes, kinds, 0); err != nil || got != own {
		t.Fatalf("ProfileFingerprint of a row carrying a digest and no content = %q, %v; want its own %s: the pair is read only together", got, err, own)
	}
}
