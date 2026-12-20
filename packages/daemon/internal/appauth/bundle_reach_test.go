package appauth

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

// A bundle holds a lease minted on every owner of a repository of the claim the role's App is
// installed on, whatever a configured pair moved away from one of them. The pair moves one
// repository, not the account, so the owner's repositories are reached by that owner's own
// installation token, and the repository the pair moved is reached by the token of the owner
// GitHub holds it under.
//
// The case: the claim works cybermonklabs/legion, sjawhar/oh-my-pi and sjawhar/tools, the pair
// sjawhar/legion -> cybermonklabs/legion resolves, the App is installed on both accounts, and the
// issue is recorded on sjawhar/oh-my-pi. The sjawhar directory then holds sjawhar's own lease,
// which reaches sjawhar/tools too. The fault this test caught: the bundle's leases
// were cut for the owner mintOwner answered for the owner serving the role's repository, which
// for an owner a pair moved a repository away from was the owner it moved to even where that
// account had an installation of its own, so `legion gh` on sjawhar/tools picked the sjawhar
// directory, which was minted on another owner's installation, and GitHub refused it.
func TestTheBundleReachesEveryOwnerTheAppIsInstalledOn(t *testing.T) {
	served := servesOneOf("cybermonklabs/legion", "sjawhar/oh-my-pi", "sjawhar/tools")
	credential := GitHubCredential(sourceOf(ownerTokens{}, installedOnOwners("cybermonklabs", "sjawhar")), served,
		ghrepo.MustRenames(legionRename), nil, nil, RoleApps{}, claimsOf("cybermonklabs/legion", "sjawhar/tools"),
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

// An owner a resolving pair moved the issue's repository away from keeps its directory where the
// App is installed on it but the claim works no repository of its own there: the directory holds
// the lease of the owner the pair moved the repository to, as it does for such an owner the App is
// not installed on, since the one repository the claim reaches under that name is the one the pair
// moved. A pod launched while both names were served holds that directory and its GH_CONFIG_DIR
// may name it, so a bundle without it would stop that pod's refresh.
func TestAMovedAwayOwnerOfNoClaimRepositoryHoldsTheMovedRepositorysLease(t *testing.T) {
	served := servesOneOf("cybermonklabs/legion")
	installed := NewInstalled()
	credential := GitHubCredential(sourceOf(ownerTokens{}, installedOnOwners("cybermonklabs", "sjawhar")), served,
		ghrepo.MustRenames(legionRename), installed, nil, RoleApps{}, nil, quietBundleLog())
	issue := ghrepo.MustParse("sjawhar/legion")

	bundle, err := credential(context.Background(), "", claim.RoleImplementer, issue)
	if err != nil {
		t.Fatalf("credential: %v", err)
	}
	if want := []string{"cybermonklabs", "sjawhar"}; !slices.Equal(bundle.DirNames(), want) || bundle.Default != "cybermonklabs" {
		t.Fatalf("the bundle holds %q with default %q, want %q with default cybermonklabs", bundle.DirNames(), bundle.Default, want)
	}
	if tokens := bundleTokens(t, bundle); tokens["sjawhar"] != "implement-token-for-cybermonklabs" {
		t.Errorf("the sjawhar directory holds %q, want cybermonklabs' lease of the repository the pair moved", tokens["sjawhar"])
	}
	if dirs := GitHubDirs(served, ghrepo.MustRenames(legionRename), installed, nil, nil, []AppRole{Implement}, issue); !slices.Equal(dirs, bundle.DirNames()) {
		t.Errorf("GitHubDirs = %q, want the bundle's own %q", dirs, bundle.DirNames())
	}
}

// leaseOwner is the owner a fake lease token is minted on.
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

// dirNames is the keys of m, for a failure that says what the bundle held.
func dirNames[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for key := range m {
		out = append(out, key)
	}
	return out
}
