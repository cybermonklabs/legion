package requests

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/githubname"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secrets"
)

// TestAKMSScopeTokenIsSharedOnlyByReleasesOfOneSecret: two releases of one github-app-kms secret's
// value-token scope mint once, and a second secret holding the very same value mints its own. A
// github-app-kms value holds no secret, and BROKER_KMS_APP_SECRETS binds a key version to one
// secret by name, so a token held by the value's bytes alone would serve that second secret a
// token its binding never let it mint. A github-app release's key is its value alone, as before,
// since that value holds the key it mints with. Named revert: key a github-app-kms release by its
// value alone, and the second secret is served the first one's token; leave such a release
// unkeyed, and its two releases mint twice.
// If this test fails because it is brittle, delete it.
func TestAKMSScopeTokenIsSharedOnlyByReleasesOfOneSecret(t *testing.T) {
	t.Parallel()
	value := policytest.TypeValue(policy.TypeGitHubAppKMS)
	scope := &secrets.GitHubScope{Accounts: []string{"acme"}, Permissions: map[string]string{"contents": "read", "metadata": "read"}, Value: githubname.ValueToken}
	var tokens scopeTokens
	mints := 0
	mint := func(context.Context) (secrets.Minted, error) {
		mints++
		return secrets.Minted{Value: fmt.Sprintf("ghs_token_%d", mints), Expires: time.Now().Add(time.Hour)}, nil
	}
	release := func(source string) string {
		t.Helper()
		key, keyed := scopeKeyOf(policy.TypeGitHubAppKMS, source, value, scope)
		if !keyed {
			t.Fatalf("a github-app-kms release of %s's value-token scope is served no scope token; want one", source)
		}
		minted, _, _, err := tokens.serve(t.Context(), key, []string{source}, time.Now, mint)
		if err != nil {
			t.Fatalf("serve %s's scope: %v", source, err)
		}
		return minted.Value
	}
	first, second := release("LEGION_APP"), release("LEGION_APP")
	if first != second || mints != 1 {
		t.Fatalf("two releases of LEGION_APP's scope were answered %q and %q with %d mints; want one token, minted once", first, second, mints)
	}
	if copied := release("MALLORY_APP"); copied == first || mints != 2 {
		t.Fatalf("MALLORY_APP, holding LEGION_APP's value, was answered %q with %d mints; want a token of its own, minted for it", copied, mints)
	}
	appKey, _ := scopeKeyOf(policy.TypeGitHubApp, "LEGION_APP", value, scope)
	if twin, _ := scopeKeyOf(policy.TypeGitHubApp, "TWIN_APP", value, scope); twin != appKey {
		t.Fatal("two github-app secrets of one value have two scope keys; want the one key of the value, as #10002 keys them")
	}
}
