package tmux

import (
	"context"
	"log/slog"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// The runtime's refresh of the panes' credentials builds each pane's bundle, whose mints read
// GitHub, on a context tagged credential_refresh, so none of those mints counts under other.
func TestTheCredentialRefreshCountsUnderItsOwnKind(t *testing.T) {
	widgets := ghrepo.MustParse("acme/widgets")
	apps := appauth.RoleApps{Plan: planOf43}
	credential := appauth.GitHubCredential(appLeaseTokens{}, servesOneOf(widgets), ghrepo.Renames{}, nil, nil, apps, slog.Default())
	var mu sync.Mutex
	var kinds []string
	noting := func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
		mu.Lock()
		kinds = append(kinds, githubrate.CallerOf(ctx))
		mu.Unlock()
		return credential(ctx, issue, role, repo)
	}
	f := newFakeServerRuntimeWith(t, nil, slog.New(slog.DiscardHandler), func(o *Options) {
		o.GitHubBundles = appauth.BundlesOver(noting, apps)
	})
	token, err := claim.AgentToken("omp", "LEGION-43", claim.Agent("coder"))
	if err != nil {
		t.Fatal(err)
	}
	f.track(runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: token, Incarnation: "4242:1",
		Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"}}, "LEGION-43", widgets, "acme", "coder")

	f.refreshGitHubCredentials(context.Background())
	mu.Lock()
	defer mu.Unlock()
	if len(kinds) == 0 {
		t.Fatal("the refresh built no bundle")
	}
	for _, kind := range kinds {
		if kind != "credential_refresh" {
			t.Fatalf("the refresh built bundles under the caller kinds %q, want each credential_refresh", kinds)
		}
	}
}
