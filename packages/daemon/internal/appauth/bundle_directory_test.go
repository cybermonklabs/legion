package appauth

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

// Every installed owner's directory holds that owner's installation-wide lease. A resolving
// rename gives an owner with no installation an alias for the moved-to owner's lease, but never
// replaces a lease when the old owner has its own installation.
//
// The project serves cybermonklabs/legion, cybermonklabs/tools and sjawhar/tools, and the pair
// sjawhar/legion -> cybermonklabs/legion resolves. Both accounts have installations, so each
// directory holds its own owner's lease whichever repository the issue is recorded on.
func TestEveryDirectoryHoldsTheLeaseOfTheOwnerItsNameMeans(t *testing.T) {
	names := []string{"cybermonklabs/legion", "cybermonklabs/tools", "sjawhar/tools"}
	served := servesOneOf(names...)
	renames := ghrepo.MustRenames(legionRename)
	for _, rec := range []string{"sjawhar/tools", "sjawhar/legion", "cybermonklabs/tools", "cybermonklabs/legion"} {
		t.Run("an issue recorded on "+rec, func(t *testing.T) {
			credential := GitHubCredential(sourceOf(ownerTokens{}, installedOnOwners("cybermonklabs", "sjawhar")), served,
				renames, nil, nil, RoleApps{},
				quietBundleLog())

			bundle, err := credential(context.Background(), "", claim.RoleImplementer, ghrepo.MustParse(rec))
			if err != nil {
				t.Fatalf("credential: %v", err)
			}
			tokens := bundleTokens(t, bundle)
			if len(tokens) != 2 || tokens["cybermonklabs"] == "" || tokens["sjawhar"] == "" {
				t.Fatalf("the bundle holds %v, want a directory for each installed owner", tokens)
			}
			for dir, token := range tokens {
				if strings.Contains(dir, "/") {
					t.Fatalf("the bundle holds the repository directory %s: a directory is an owner account", dir)
				}
				owner, ok := leaseOwner(token)
				if !ok {
					t.Fatalf("the lease of %s names no owner: %q", dir, token)
				}
				if owner != dir {
					t.Errorf("the directory %s holds a lease minted on %s, want %s: a directory holds the lease of the owner its own name means",
						dir, owner, dir)
				}
			}
		})
	}
}

type quotaBundleTokens struct{ ownerTokens }

func (t quotaBundleTokens) Token(ctx context.Context, role AppRole, owner string) (Lease, error) {
	lease, err := t.ownerTokens.Token(ctx, role, owner)
	lease.Installation = map[string]string{"acme": "101", "example-org": "202"}[owner]
	return lease, err
}

func TestGitHubBundleBindsInstallationToItsOwnLease(t *testing.T) {
	credential := GitHubCredential(sourceOf(quotaBundleTokens{}, installedOnOwners("acme", "example-org")),
		servesOneOf("acme/widgets", "example-org/widgets"), ghrepo.Renames{}, nil, nil, RoleApps{}, quietBundleLog())
	bundle, err := credential(context.Background(), "", claim.RoleImplementer, ghrepo.MustParse("acme/widgets"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct{ owner, installation, token string }{
		{"acme", "101", "implement-token-for-acme"},
		{"example-org", "202", "implement-token-for-example-org"},
	} {
		prefix := fmt.Sprintf("# legion-installation %s %x\n", want.installation, sha256.Sum256([]byte(want.token)))
		if !strings.HasPrefix(bundle.Dirs[want.owner].Hosts, prefix) {
			t.Errorf("directory %s did not carry its own lease's installation and token binding", want.owner)
		}
	}
}
