package sandbox

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A same-role launch finishes after the refresh read the slot but before it writes. Both
// operations use the same App, so the refresh's memo cannot tell the two leases apart.
func TestARefreshALaunchOvertakesLeavesTheSlotOnTheLaunchesToken(t *testing.T) {
	t.Parallel()
	root := rootSpec(t)
	next := root
	next.Generation++
	var g *rig
	interleave, launched := false, false
	lease := "initial"
	g = newRig(t, nil, withOptions(func(o *Options) {
		o.GitHubBundles = appauth.BundlesOf(func(ctx context.Context, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
			bundle, err := namedAppBundle(lease)(ctx, role, repo)
			if interleave && role == root.Role {
				interleave = false
				lease = "launch"
				g.spawn(next)
				launched = true
			}
			return bundle, err
		})
	}))
	name := g.spawn(root).Sandbox.Name
	lease = "refresh"
	interleave = true
	g.r.refreshGitHubCredentials(g.ctx)
	if !launched {
		t.Fatal("the launch did not overtake the refresh's read")
	}
	const want = "ghs_review_launch"
	if start := lastStart(t, g, next.Claim); start.Generation != next.Generation || start.GitHubCredential == nil ||
		start.GitHubCredential.TokenDigest != shimwire.GitHubTokenDigest(want) {
		t.Fatalf("generation %d names %+v, want generation %d and the launch lease's digest", start.Generation, start.GitHubCredential, next.Generation)
	}
	if got := slotHostsToken(t, g, name, root.Role); got != want {
		t.Fatalf("the refresh replaced the launch token with %q, want %q", got, want)
	}
}

// The stored claim has its slot's role. Edit the launch record rather than spawning a re-roled
// claim, which this release does not accept. A tick uses the record only if it is at least as
// recent as the generation the tick read from the store.
func TestARefreshReadsTheLaunchRecordOnlyOfTheClaimsLatestGeneration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		generation uint64
		want       string
	}{
		{"tick read an older claim", 1, "ghs_review_current"},
		{"record is of the current generation", 2, "ghs_review_current"},
		{"claim is newer than the record", 3, "ghs_implement_current"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRig(t, nil, withOptions(func(o *Options) {
				o.GitHubBundles = appauth.BundlesOf(namedAppBundle("current"))
			}))
			name := g.spawn(rootSpec(t)).Sandbox.Name
			g.store.mu.Lock()
			g.store.claims = append(g.store.claims, supervise.Claim{
				Token: deploymentImplementer, Issue: testTree, Role: claim.RoleImplementer, Generation: tc.generation,
			})
			g.store.mu.Unlock()
			editSecret(g, roleSecretName(name, claim.RoleImplementer), func(s *corev1.Secret) {
				s.Annotations[launchedRoleAnnotation] = launchedRecord(2, claim.RoleTester)
				s.Data[GitHubHostsKey("sjawhar")] = []byte(ghconfig.Hosts("ghs_stale"))
			})
			g.r.refreshGitHubCredentials(g.ctx)
			if got := slotHostsToken(t, g, name, claim.RoleImplementer); got != tc.want {
				t.Errorf("with stored generation %d and launch record at 2 the slot holds %q, want %q", tc.generation, got, tc.want)
			}
		})
	}
}
