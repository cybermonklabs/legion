package secrets_test

import (
	"maps"
	"reflect"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/githubname"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secrets"
)

func TestEachGitHubMinterNamesEveryAccountItMintedFor(t *testing.T) {
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	profile := map[string]string{"contents": "write", "metadata": "read"}
	readOnly := map[string]string{"contents": "read", "metadata": "read"}
	github := newProfileGitHub(t)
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

func TestEachGitHubMinterNamesEachAccountsInstallation(t *testing.T) {
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	profile := map[string]string{"contents": "write", "metadata": "read"}
	readOnly := map[string]string{"contents": "read", "metadata": "read"}
	github := newProfileGitHub(t)
	app := secrets.GitHubApp{Base: github.server.URL, HTTP: github.server.Client()}
	appValue := githubAppValue(t, "123456", key)
	appMint := func(scope *secrets.GitHubScope) (secrets.Minted, error) {
		return app.Mint(t.Context(), secrets.MintRequest{Value: appValue, GitHub: scope})
	}
	kms := newKMSRig(t)
	kmsSource := kmsSecretOf(kmsVersion(1))
	kmsMint := func(scope *secrets.GitHubScope) (secrets.Minted, error) {
		return kms.app.MintKMS(t.Context(), secrets.MintRequest{Name: kmsSource, Source: kmsSource, Type: policy.TypeGitHubAppKMS, Value: kmsAppValue(t, kmsAppID, kmsVersion(1)), GitHub: scope})
	}
	installations := storedValue(t, map[string]storedEntry{
		"Acme-Org": stored(41, "ghs_stored_acme", fresh, profile),
		"ada":      stored(42, "ghs_stored_ada", fresh, profile),
	})
	storedMint := func(scope *secrets.GitHubScope) (secrets.Minted, error) { return mintStored(installations, scope) }
	appAcme, appAda := secrets.TokenScope{Account: "acme-org", InstallationID: 1}, secrets.TokenScope{Account: "ada", InstallationID: 2}
	kmsAcme := secrets.TokenScope{Account: "acme", InstallationID: 1}
	storedAcme, storedAda := secrets.TokenScope{Account: "acme-org", InstallationID: 41}, secrets.TokenScope{Account: "ada", InstallationID: 42}

	for _, row := range []struct {
		name   string
		mint   func(*secrets.GitHubScope) (secrets.Minted, error)
		scope  *secrets.GitHubScope
		scopes map[string]secrets.TokenScope
	}{
		{"github-app, the installations object", appMint, scopeOf(githubname.ValueInstallations, profile, "ada", "acme-org", "bob"), map[string]secrets.TokenScope{"acme-org": appAcme, "ada": appAda}},
		{"github-app, one account's bare token", appMint, scopeOf(githubname.ValueToken, profile, "ada"), map[string]secrets.TokenScope{"ada": appAda}},
		{"github-app, the App's own JSON Web Token", appMint, &secrets.GitHubScope{Value: githubname.ValueApp}, nil},
		{"github-app-kms, the installations object", kmsMint, scopeOf(githubname.ValueInstallations, readOnly, "acme"), map[string]secrets.TokenScope{"acme": kmsAcme}},
		{"github-app-kms, one account's bare token", kmsMint, scopeOf(githubname.ValueToken, readOnly, "acme"), map[string]secrets.TokenScope{"acme": kmsAcme}},
		{"github-installations, the installations object", storedMint, scopeOf(githubname.ValueInstallations, profile, "ada", "bob", "acme-org"), map[string]secrets.TokenScope{"acme-org": storedAcme, "ada": storedAda}},
		{"github-installations, one account's bare token", storedMint, scopeOf(githubname.ValueToken, profile, "acme-org"), map[string]secrets.TokenScope{"acme-org": storedAcme}},
	} {
		t.Run(row.name, func(t *testing.T) {
			minted, err := row.mint(row.scope)
			if err != nil {
				t.Fatalf("Mint: %v", err)
			}
			if !maps.Equal(minted.Scopes, row.scopes) || (row.scopes == nil) != (minted.Scopes == nil) {
				t.Errorf("Minted.Scopes = %v; want %v, the installation of each account the release minted for", minted.Scopes, row.scopes)
			}
		})
	}
}
