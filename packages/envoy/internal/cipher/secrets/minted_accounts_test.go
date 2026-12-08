package secrets_test

import (
	"reflect"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/githubname"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secrets"
)

// TestEachGitHubMinterNamesEveryAccountItMintedFor: a github-app and a github-installations
// release name in Minted.Accounts every account they minted a token for, sorted and in lower case
// as LeftOut's keys are, whether or not the cut left anything out on it, and no account of the
// scope they minted nothing for. LeftOut names only the accounts whose cut left something out, so
// the broker's log of left-out permissions (requests' noteLeftOut) reads Accounts to know that an
// entry logged on an account is no longer left out. GitHub lists Acme-Org's installation under its
// login in capitals, and the stored value keys it so; both name it acme-org.
//
// The named revert: leave Accounts unset, and every row names no account.
func TestEachGitHubMinterNamesEveryAccountItMintedFor(t *testing.T) {
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	profile := map[string]string{"contents": "write", "metadata": "read"}
	readOnly := map[string]string{"contents": "read", "metadata": "read"}
	github := newProfileGitHub(t)
	// ada's installation holds contents at read alone, so the cut leaves contents:write out on ada
	// and nothing on Acme-Org, whose installation holds every grant.
	github.setHeld("2", readOnly)
	app := secrets.GitHubApp{Base: github.server.URL, HTTP: github.server.Client()}
	appValue := githubAppValue(t, "123456", key)
	appMint := func(scope *secrets.GitHubScope) (secrets.Minted, error) {
		return app.Mint(t.Context(), secrets.MintRequest{Value: appValue, GitHub: scope})
	}
	installations := storedValue(t, map[string]storedEntry{
		"Acme-Org": stored(41, "ghs_stored_acme", fresh, profile),
		"ada":      stored(42, "ghs_stored_ada", fresh, readOnly),
	})
	storedMint := func(scope *secrets.GitHubScope) (secrets.Minted, error) { return mintStored(installations, scope) }
	adaLeftOut := map[string][]string{"ada": {"contents:write"}}

	for _, row := range []struct {
		name     string
		mint     func(*secrets.GitHubScope) (secrets.Minted, error)
		scope    *secrets.GitHubScope
		accounts []string
		leftOut  map[string][]string
	}{
		{"github-app, the installations object", appMint, scopeOf(githubname.ValueInstallations, profile, "ada", "acme-org"), []string{"acme-org", "ada"}, adaLeftOut},
		{"github-app, one account's bare token", appMint, scopeOf(githubname.ValueToken, profile, "acme-org"), []string{"acme-org"}, nil},
		{"github-installations, the installations object", storedMint, scopeOf(githubname.ValueInstallations, profile, "ada", "bob", "acme-org"), []string{"acme-org", "ada"}, adaLeftOut},
		{"github-installations, one account's bare token", storedMint, scopeOf(githubname.ValueToken, profile, "ada"), []string{"ada"}, adaLeftOut},
	} {
		t.Run(row.name, func(t *testing.T) {
			minted, err := row.mint(row.scope)
			if err != nil {
				t.Fatalf("Mint: %v", err)
			}
			if !slices.Equal(minted.Accounts, row.accounts) {
				t.Errorf("Minted.Accounts = %q; want %q, every account the release minted for", minted.Accounts, row.accounts)
			}
			if !reflect.DeepEqual(minted.LeftOut, row.leftOut) {
				t.Errorf("Minted.LeftOut = %v; want %v", minted.LeftOut, row.leftOut)
			}
		})
	}
}
