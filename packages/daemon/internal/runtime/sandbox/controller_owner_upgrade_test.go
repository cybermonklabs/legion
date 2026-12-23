package sandbox

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// controllerOwnerUpgradeLeases can refuse every read mint while still recording the attempt.
// Clearing refuse lets the same installation answer on a later refresh.
type controllerOwnerUpgradeLeases struct {
	namedLeases
	refuse     atomic.Bool
	successful atomic.Int64
}

func (l *controllerOwnerUpgradeLeases) ReadToken(ctx context.Context, app appauth.AppRole, owner string) (appauth.Lease, error) {
	lease, err := l.namedLeases.ReadToken(ctx, app, owner)
	if err != nil {
		return lease, err
	}
	if l.refuse.Load() {
		return appauth.Lease{}, appauth.ErrNarrowingRefused
	}
	l.successful.Add(1)
	return lease, nil
}

// A narrowed daemon could launch a controller with no gh directory even though the review App
// was installed on an owner unrelated to any project repository. The upgraded daemon must discover
// that owner through an actual bundle mint, then replace the controller's fixed empty projection at
// its next launch. The boot proof alone is not enough: a missing or refused installation cannot
// furnish a replacement's directory and must not cause repeated replacements.
func TestControllerOwnerUpgradeReplacesOnlyAfterSuccessfulMint(t *testing.T) {
	t.Parallel()
	const owner = "outside"
	served := func(ghrepo.Repository) bool { return false }
	renames := ghrepo.Renames{}

	for _, tc := range []struct {
		name      string
		installed bool
		refuse    bool
	}{
		{name: "installed owner", installed: true},
		{name: "installation removed after boot proof"},
		{name: "all mints refused", installed: true, refuse: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// This stand-in is the narrowed daemon's result with no project repositories. Its
			// boot proof already knows the owner, but its controller launch minted no bundle.
			oldInstalled, oldLeft := appauth.NewInstalled(), appauth.NewLeftOut()
			oldInstalled.RecordProof(appauth.Review, []string{owner})
			g := newRig(t, nil, withOptions(func(o *Options) {
				o.ControllerCredential = noOwnerControllerCredential
				o.GitHubDirs = func(repo ghrepo.Repository, roles []appauth.AppRole) []string {
					return appauth.GitHubDirs(served, renames, oldInstalled, oldLeft, roles, repo)
				}
			}))
			spec := controllerSpec(t)
			loc := g.spawn(spec)
			secretName := roleSecretName(loc.Sandbox.Name, claim.RoleController)
			secret := g.secret(secretName)
			if secret == nil {
				t.Fatal("the controller's role Secret is missing")
			}
			if recorded, ok := secret.Data[GitHubDefaultKey]; !ok || len(recorded) != 0 {
				t.Fatalf("the old controller records default %q (present %t), want an empty default", recorded, ok)
			}
			ghVolume := roleVolume(claim.SlotVolumeGH, claim.RoleController)
			empty := false
			for _, volume := range g.pod(loc.Sandbox.Name).Spec.Volumes {
				if volume.Name == ghVolume && volume.EmptyDir != nil && volume.Secret == nil {
					empty = true
				}
			}
			if !empty {
				t.Fatalf("the old controller has no empty gh volume %s", ghVolume)
			}

			installed, left := appauth.NewInstalled(), appauth.NewLeftOut()
			installed.RecordProof(appauth.Review, []string{owner})
			if owners, known := installed.Owners(appauth.Review); !known || !slices.Equal(owners, []string{owner}) {
				t.Fatalf("the restarted daemon's boot proof holds %v (known %t), want [%s]", owners, known, owner)
			}
			if dirs := appauth.GitHubDirs(served, renames, installed, left, []appauth.AppRole{appauth.Review}, ghrepo.Repository{}); len(dirs) != 0 {
				t.Fatalf("the boot proof alone makes %v actionable before any mint", dirs)
			}

			leases := &controllerOwnerUpgradeLeases{}
			leases.refuse.Store(tc.refuse)
			var owners installedOnOwners
			if tc.installed {
				owners = installedOnOwners{owner}
			}
			apps := sourceOf(leases, owners)
			r2 := secondRuntime(t, g, func(o *Options) {
				o.GitHubBundles = appauth.GitHubBundles(apps, served, renames, installed, left, o.RoleApps, o.Log)
				o.ControllerCredential = appauth.ControllerCredential(apps, served, renames, installed, left, o.Log)
				o.GitHubDirs = func(repo ghrepo.Repository, roles []appauth.AppRole) []string {
					return appauth.GitHubDirs(served, renames, installed, left, roles, repo)
				}
			})()
			g.connectRunning(controllerToken, loc.Sandbox.Generation)
			g.eventually("the restarted daemon to hear the controller's running child", func() bool {
				state, connected := r2.launchers.state(controllerToken, loc.Sandbox.PodUID)
				return connected && state.Child != nil
			})

			r2.refreshGitHubCredentials(g.ctx)
			drifted := r2.driftedInPod(g.pod(loc.Sandbox.Name), claim.RoleController)
			dirs := appauth.GitHubDirs(served, renames, installed, left, []appauth.AppRole{appauth.Review}, ghrepo.Repository{})
			if !tc.installed || tc.refuse {
				if len(dirs) != 0 || len(drifted) != 0 || leases.successful.Load() != 0 {
					t.Fatalf("without a successful mint, directories = %v, drift = %+v, successful mints = %d; want no actionable owner", dirs, drifted, leases.successful.Load())
				}
				if tc.refuse && !slices.Equal(leases.asked(), []string{"outside's read lease"}) {
					t.Errorf("the refresh attempted %v, want a refused read mint for outside", leases.asked())
				}
				if !tc.installed && len(leases.asked()) != 0 {
					t.Errorf("the refresh attempted %v although no installation remains", leases.asked())
				}
				originalUID := loc.Sandbox.PodUID
				for range 2 {
					spec = nextGeneration(spec, spec.Generation+1)
					spec.ResumeSessionFile = controllerSession
					next, err := r2.Resume(g.ctx, &loc, spec)
					if err != nil {
						t.Fatalf("resume the ownerless controller: %v", err)
					}
					if next.Sandbox.PodUID != originalUID {
						t.Fatalf("the controller replaced pod %s with %s without a successful mint", originalUID, next.Sandbox.PodUID)
					}
					loc = next
					r2.refreshGitHubCredentials(g.ctx)
					if held := r2.driftedInPod(g.pod(loc.Sandbox.Name), claim.RoleController); len(held) != 0 {
						t.Fatalf("the ownerless controller drifted after a kept launch: %+v", held)
					}
				}
				if !tc.installed {
					return
				}

				// Once the previously refused installation mints, it must become actionable.
				leases.refuse.Store(false)
				r2.refreshGitHubCredentials(g.ctx)
				drifted = r2.driftedInPod(g.pod(loc.Sandbox.Name), claim.RoleController)
				dirs = appauth.GitHubDirs(served, renames, installed, left, []appauth.AppRole{appauth.Review}, ghrepo.Repository{})
			}

			if !slices.Equal(dirs, []string{owner}) || leases.successful.Load() == 0 {
				t.Fatalf("after refresh, recorded directories = %v, successful mints = %d, attempts = %v; want a successfully minted and recorded owner %s", dirs, leases.successful.Load(), leases.asked(), owner)
			}
			if !slices.Equal(leases.asked(), []string{"outside's read lease"}) {
				t.Fatalf("the controller requested %v, want only outside's read lease", leases.asked())
			}
			if !slices.ContainsFunc(drifted, func(m movedAddress) bool {
				return strings.Contains(m.String(), ghVolume) && strings.Contains(m.String(), owner)
			}) {
				t.Fatalf("the old controller's drift is %+v, want its empty gh volume to lack owner %s", drifted, owner)
			}
			obs := readopt(t, g.ctx, r2, loc)[0]
			if obs.Kind != runtime.StaleAddress || !strings.Contains(obs.Detail, ghVolume) || !strings.Contains(obs.Detail, owner) {
				t.Fatalf("the controller observation is %s (%s), want StaleAddress naming %s and %s", obs.Kind, obs.Detail, ghVolume, owner)
			}

			spec = nextGeneration(spec, spec.Generation+1)
			spec.ResumeSessionFile = controllerSession
			next, err := r2.Resume(g.ctx, &loc, spec)
			if err != nil {
				t.Fatalf("resume the controller after the owner mint: %v", err)
			}
			if next.Sandbox.PodUID == loc.Sandbox.PodUID {
				t.Fatalf("the launch kept pod %s, whose gh volume has no directory for %s", loc.Sandbox.PodUID, owner)
			}
			pod := g.pod(next.Sandbox.Name)
			if items := ghItems(t, pod, claim.RoleController); !slices.Equal(items, ghItemsFor(owner)) {
				t.Fatalf("the replacement projects %+v, want the gh files for %s", items, owner)
			}
			secret = g.secret(secretName)
			if secret == nil || string(secret.Data[GitHubDefaultKey]) != owner {
				t.Fatalf("the replacement's Secret is %+v, want default %s", secret, owner)
			}
			if token, err := ghconfig.TokenFromHosts(secret.Data[GitHubHostsKey(owner)]); err != nil || token != "ghs_review_read_outside" {
				t.Fatalf("the replacement's %s token is %q (%v), want the review App's read lease", owner, token, err)
			}
			if held := r2.driftedInPod(pod, claim.RoleController); len(held) != 0 {
				t.Fatalf("the replacement still holds drift %+v", held)
			}

			spec = nextGeneration(spec, spec.Generation+1)
			stable, err := r2.Resume(g.ctx, &next, spec)
			if err != nil {
				t.Fatalf("resume the controller after replacement: %v", err)
			}
			if stable.Sandbox.PodUID != next.Sandbox.PodUID {
				t.Fatalf("the next launch replaced the already current pod %s with %s", next.Sandbox.PodUID, stable.Sandbox.PodUID)
			}
		})
	}
}
