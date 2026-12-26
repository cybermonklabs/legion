package sandbox

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/testlog"
)

type lockedLog = testlog.Buffer

func linesHolding(logged, text string) []string {
	var held []string
	for _, line := range strings.Split(logged, "\n") {
		if strings.Contains(line, text) {
			held = append(held, line)
		}
	}
	return held
}

func refusedProjectRepos() []ghrepo.Repository {
	return []ghrepo.Repository{ghrepo.MustParse("sjawhar/legion-smoke"), ghrepo.MustParse("acme/widgets")}
}

type refusingOwnerTokens struct {
	refuse *atomic.Bool
	owner  string
	app    appauth.AppRole
}

func (t refusingOwnerTokens) Token(_ context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	return t.lease(role, owner, "write")
}

func (t refusingOwnerTokens) ReadToken(_ context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	return t.lease(role, owner, "read")
}

func (t refusingOwnerTokens) lease(role appauth.AppRole, owner, kind string) (appauth.Lease, error) {
	if t.refuse.Load() && strings.EqualFold(owner, t.owner) && (t.app == "" || t.app == role) {
		return appauth.Lease{}, fmt.Errorf("the %s App on %s: %w", role, owner, appauth.ErrNarrowingRefused)
	}
	return appauth.Lease{Token: "ghs_" + string(role) + "_" + strings.ToLower(owner) + "_" + kind, ExpiresAt: staticCredentialExpiry}, nil
}

func withProjectTokens(tokens appauth.Tokens) rigOption {
	return withProjectTokensOf(tokens, nil)
}

func withProjectTokensOf(tokens appauth.Tokens, planned func(context.Context, string, claim.Role) (appauth.Planned, error)) rigOption {
	return withOptions(func(o *Options) {
		installed, left := appauth.NewInstalled(), appauth.NewLeftOut()
		apps := sourceOf(tokens, installedOnServed{repos: refusedProjectRepos})
		served := servesOneOf(refusedProjectRepos)
		o.RoleApps.Plan = planned
		o.GitHubBundles = appauth.GitHubBundles(apps, served, ghrepo.Renames{}, installed, left, o.RoleApps, o.Log)
		o.ControllerCredential = appauth.ControllerCredential(apps, served, ghrepo.Renames{}, installed, left, o.Log)
		o.GitHubDirs = func(repo ghrepo.Repository, roles []appauth.AppRole) []string {
			return appauth.GitHubDirs(served, ghrepo.Renames{}, installed, left, roles, repo)
		}
	})
}

func hostsTokens(t *testing.T, secret *corev1.Secret, dirs ...string) map[string]string {
	t.Helper()
	tokens := make(map[string]string, len(dirs))
	for _, dir := range dirs {
		token, err := ghconfig.TokenFromHosts(secret.Data[GitHubHostsKey(dir)])
		if err != nil {
			t.Errorf("%s's hosts.yml: %v", dir, err)
		}
		tokens[dir] = token
	}
	return tokens
}

func slotHostsToken(t *testing.T, g *rig, name string, slot claim.Role) string {
	t.Helper()
	secret := g.secret(roleSecretName(name, slot))
	if secret == nil {
		t.Fatalf("no Secret for slot %s of %s", slot, name)
	}
	dir := string(secret.Data[GitHubDefaultKey])
	return hostsTokens(t, secret, dir)[dir]
}

var (
	recordedSmoke = ghrepo.MustParse("sjawhar/legion-smoke")
	servingSmoke  = ghrepo.MustParse("cybermonklabs/legion-smoke")
	smokeRename   = ghrepo.MustRename("sjawhar/legion-smoke", "cybermonklabs/legion-smoke")
)

type namedLeases struct {
	mu     sync.Mutex
	minted []string
}

func (l *namedLeases) lease(role appauth.AppRole, owner, kind string) (appauth.Lease, error) {
	l.mu.Lock()
	l.minted = append(l.minted, owner+"'s "+kind+" lease")
	l.mu.Unlock()
	return appauth.Lease{Token: leaseNamed(role, owner, kind), ExpiresAt: staticCredentialExpiry}, nil
}

func (l *namedLeases) Token(_ context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	return l.lease(role, strings.ToLower(owner), "write")
}

func (l *namedLeases) ReadToken(_ context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	return l.lease(role, strings.ToLower(owner), "read")
}

func (l *namedLeases) asked() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Compact(slices.Sorted(slices.Values(l.minted)))
}

func leaseNamed(role appauth.AppRole, owner, kind string) string {
	return "ghs_" + string(role) + "_" + kind + "_" + owner
}
