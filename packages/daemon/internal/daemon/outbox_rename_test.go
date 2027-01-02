package daemon

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

var transferredLegion = ghrepo.MustRenames(ghrepo.MustRename(renameFrom, renameTo))

var transferStates = []struct {
	name    string
	renames ghrepo.Renames
	served  []string
	want    string
}{
	{name: "state A: the pair configured", renames: transferredLegion,
		served: []string{"cybermonklabs/legion"}, want: "cybermonklabs/legion"},
	{name: "state B: the pair configured and the old owner's other repository served", renames: transferredLegion,
		served: []string{"cybermonklabs/legion", "sjawhar/oh-my-pi"}, want: "cybermonklabs/legion"},
	{name: "no pair configured", served: []string{"sjawhar/legion"}, want: "sjawhar/legion"},
}

func renamedRepositories(served []string, renames ghrepo.Renames) *repositories {
	repos := newRepositories("LEGION", renames)
	for _, repo := range served {
		repos.fill(ghrepo.MustParse(repo))
	}
	return repos
}

type identityTokens struct{ roleTokens }

func (t identityTokens) Token(ctx context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	lease, err := t.roleTokens.Token(ctx, role, owner)
	lease.Identity = runtime.GitIdentity{Name: "legion-" + string(role) + "[bot] of " + owner, Email: owner + "@users.noreply.github.com"}
	return lease, err
}

func TestTheGitIdentityOfATreeRecordedBeforeAConfiguredRenameIsMintedForTheOwnerGitHubServes(t *testing.T) {
	t.Parallel()
	recorded := ghrepo.MustParse("sjawhar/legion")
	for _, tc := range transferStates {
		t.Run(tc.name, func(t *testing.T) {
			owner := ghrepo.MustParse(tc.want).Owner()
			w := &workflowRuntime{tokens: identityTokens{}, repositories: renamedRepositories(tc.served, tc.renames)}
			want := runtime.GitIdentity{Name: "legion-implement[bot] of " + owner, Email: owner + "@users.noreply.github.com"}

			launch, err := w.identityAs(context.Background(), appauth.Implement, claim.RoleImplementer, recorded)
			if err != nil || launch != want {
				t.Fatalf("the identity of a launch on %s = %+v, %v; want %+v", recorded, launch, err, want)
			}
		})
	}
}
