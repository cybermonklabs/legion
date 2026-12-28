package appauth

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
)

func TestTheBundleReachesEveryOwnerTheAppIsInstalledOn(t *testing.T) {
	served := servesOneOf("cybermonklabs/legion", "sjawhar/oh-my-pi", "sjawhar/tools")
	credential := GitHubCredential(sourceOf(ownerTokens{}, installedOnOwners("cybermonklabs", "sjawhar")), served,
		ghrepo.MustRenames(legionRename), nil, nil, RoleApps{},
		quietBundleLog())

	bundle, err := credential(context.Background(), "", claim.RoleImplementer, ghrepo.MustParse("sjawhar/oh-my-pi"))
	if err != nil {
		t.Fatalf("credential: %v", err)
	}
	tokens := bundleTokens(t, bundle)
	minted := map[string]bool{}
	for _, token := range tokens {
		owner, ok := leaseOwner(token)
		if !ok {
			t.Fatalf("the lease %q names no owner: the fakes render every lease as <app>-token-for-<owner> or <app>-read-for-<owner>", token)
		}
		minted[owner] = true
	}
	for _, want := range []string{"cybermonklabs/legion", "sjawhar/oh-my-pi", "sjawhar/tools"} {
		if owner := strings.ToLower(ghrepo.MustParse(want).Owner()); !minted[owner] {
			t.Errorf("no lease of the bundle is minted on %s, which serves %s; the bundle holds %v minted on %v",
				owner, want, slices.Sorted(slices.Values(dirNames(tokens))), slices.Sorted(slices.Values(dirNames(minted))))
		}
	}
	if want := "implement-token-for-sjawhar"; tokens["sjawhar"] != want {
		t.Errorf("the sjawhar directory holds %q, want %q: the pair moved one repository, not the account",
			tokens["sjawhar"], want)
	}
}

func TestAMovedAwayOwnerWithAnInstallationKeepsItsOwnLease(t *testing.T) {
	served := servesOneOf("cybermonklabs/legion")
	installed := NewInstalled()
	credential := GitHubCredential(sourceOf(ownerTokens{}, installedOnOwners("cybermonklabs", "sjawhar")), served,
		ghrepo.MustRenames(legionRename), installed, nil, RoleApps{}, quietBundleLog())
	issue := ghrepo.MustParse("sjawhar/legion")

	bundle, err := credential(context.Background(), "", claim.RoleImplementer, issue)
	if err != nil {
		t.Fatalf("credential: %v", err)
	}
	if want := []string{"cybermonklabs", "sjawhar"}; !slices.Equal(bundle.DirNames(), want) || bundle.Default != "cybermonklabs" {
		t.Fatalf("the bundle holds %q with default %q, want %q with default cybermonklabs", bundle.DirNames(), bundle.Default, want)
	}
	if tokens := bundleTokens(t, bundle); tokens["sjawhar"] != "implement-token-for-sjawhar" || tokens["cybermonklabs"] != "implement-token-for-cybermonklabs" {
		t.Errorf("the bundle holds %v, want each installed owner's own lease", tokens)
	}
	if dirs := GitHubDirs(served, ghrepo.MustRenames(legionRename), installed, nil, []AppRole{Implement}, issue); !slices.Equal(dirs, bundle.DirNames()) {
		t.Errorf("GitHubDirs = %q, want the bundle's own %q", dirs, bundle.DirNames())
	}
}

func leaseOwner(token string) (string, bool) {
	for _, mark := range []string{"-token-for-", "-read-for-"} {
		_, owner, found := strings.Cut(token, mark)
		if !found || owner == "" {
			continue
		}
		return owner, true
	}
	return "", false
}

func dirNames[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for key := range m {
		out = append(out, key)
	}
	return out
}
