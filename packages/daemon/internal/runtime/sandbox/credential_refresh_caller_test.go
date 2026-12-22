package sandbox

import (
	"context"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

// refreshKinds is the caller kind of each context a mint was handed (githubrate.CallerOf).
type refreshKinds struct {
	mu    sync.Mutex
	kinds []string
}

func (k *refreshKinds) add(ctx context.Context) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.kinds = append(k.kinds, githubrate.CallerOf(ctx))
}

func (k *refreshKinds) take() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	kinds := k.kinds
	k.kinds = nil
	return kinds
}

// kindTokens mints as staticTokens does, noting the caller kind of each mint.
type kindTokens struct{ seen *refreshKinds }

func (k kindTokens) Token(ctx context.Context, repo ghrepo.Repository) (string, error) {
	k.seen.add(ctx)
	return staticTokens{}.Token(ctx, repo)
}

// The runtime's refresh of the pods' credentials, each tick, mints the provisioning tokens, the
// roles' bundles and the repository caches' tokens on a context tagged credential_refresh, so
// none of those mints counts under other.
func TestTheCredentialRefreshCountsUnderItsOwnKind(t *testing.T) {
	t.Parallel()
	seen := &refreshKinds{}
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.Tokens = kindTokens{seen: seen}
		o.GitHubBundles = appauth.BundlesOf(func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
			seen.add(ctx)
			return staticCredential(ctx, issue, role, repo)
		})
	}))
	spawnIssue(t, g, "LEGION-301")
	seen.take()

	g.r.refreshGitHubCredentials(g.ctx)
	g.r.refreshCacheTokens(g.ctx)
	got := seen.take()
	if len(got) == 0 {
		t.Fatal("the refresh minted nothing")
	}
	for _, kind := range got {
		if kind != "credential_refresh" {
			t.Fatalf("the refresh minted under the caller kinds %q, want each credential_refresh", got)
		}
	}
}

// The cache sweep mints under its own kind, not the credential refresh's.
func TestTheOrphanSweepCountsUnderItsOwnKind(t *testing.T) {
	t.Parallel()
	seen := &refreshKinds{}
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.Tokens = kindTokens{seen: seen}
		o.CacheRepositories = func() []ghrepo.Repository { return []ghrepo.Repository{cacheRepo} }
	}))

	if err := g.r.SweepRepositoryCaches(g.ctx); err != nil {
		t.Fatalf("SweepRepositoryCaches: %v", err)
	}
	got := seen.take()
	if len(got) == 0 {
		t.Fatal("the cache sweep minted nothing")
	}
	for _, kind := range got {
		if kind != "orphan_sweep" {
			t.Fatalf("the cache sweep minted under the caller kinds %q, want each orphan_sweep", got)
		}
	}
}
