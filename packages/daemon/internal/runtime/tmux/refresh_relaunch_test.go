package tmux

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Simulate the three steps of a relaunch under launchMu: forget the old pane, write the
// new role's bundle, and track the new pane. The refresh must not write for the forgotten pane.
func TestARefreshOfALetGoPaneLeavesTheRelaunchsBundle(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"before the refresh snapshot", "during the refresh render"} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			r, old, next, repo := credentialRelaunchRig(t)
			relaunched := false
			relaunch := func() {
				r.launchMu.Lock()
				defer r.launchMu.Unlock()
				if err := replaceCredentialPane(ctx, r, old, next, repo); err != nil {
					t.Fatal(err)
				}
				relaunched = true
			}
			r.newGitHubBundles = appauth.BundlesOf(func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
				if !relaunched {
					relaunch()
				}
				return staticCredential(ctx, issue, role, repo)
			})
			if name == "before the refresh snapshot" {
				relaunch()
			}
			r.refreshGitHubCredentials(ctx)
			if !relaunched {
				t.Fatal("the relaunch never happened")
			}
			wantTesterCredential(t, r, next.Claim)
		})
	}
}

// Once the refresh is writing a watched pane's bundle, a relaunch must wait for it and write last.
func TestARelaunchAtTheMomentOfARefreshsWriteWaitsForItAndWritesLast(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, old, next, repo := credentialRelaunchRig(t)
	writing, held := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(held) })
	t.Cleanup(release)
	r.writeBundle = func(root string, bundle ghconfig.Bundle, modes paneuser.Modes) ([]string, error) {
		close(writing)
		<-held
		return ghconfig.WriteBundle(root, bundle, modes)
	}
	refreshed := make(chan struct{})
	go func() {
		defer close(refreshed)
		r.refreshGitHubCredentials(ctx)
	}()
	testwait.Receive(t, "the refresh to reach its bundle write", writing)
	waited, relaunched := make(chan struct{}), make(chan struct{})
	var relaunchErr error
	go func() {
		defer close(relaunched)
		if !r.launchMu.TryLock() {
			close(waited)
			r.launchMu.Lock()
		}
		defer r.launchMu.Unlock()
		relaunchErr = replaceCredentialPane(ctx, r, old, next, repo)
	}()
	select {
	case <-waited:
	case <-relaunched:
	case <-time.After(testwait.Remaining(t)):
		t.Fatal("the relaunch neither waited nor finished")
	}
	release()
	testwait.Receive(t, "the refresh to finish", refreshed)
	testwait.Receive(t, "the relaunch to finish", relaunched)
	if relaunchErr != nil {
		t.Fatal(relaunchErr)
	}
	wantTesterCredential(t, r, next.Claim)
	select {
	case <-waited:
	default:
		t.Fatal("the relaunch took the launch lock while the refresh was writing")
	}
	if watched := r.trackedProcesses(); len(watched) != 1 || watched[0].locator.Incarnation != next.Incarnation || watched[0].role != claim.RoleTester {
		t.Fatalf("the watch holds %+v, want only the tester pane %s", watched, next.Incarnation)
	}
}

func credentialRelaunchRig(t *testing.T) (*Runtime, runtime.Locator, runtime.Locator, ghrepo.Repository) {
	t.Helper()
	token := claim.Token("legion-omp-legion-48-implementer")
	repo := ghrepo.MustParse("acme/widgets")
	old := runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: token, Incarnation: "4242:1",
		Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"}}
	next := runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: token, Incarnation: "4242:2",
		Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%2"}}
	r := &Runtime{
		stateDir:             t.TempDir(),
		newGitHubBundles:     appauth.BundlesOf(staticCredential),
		controllerCredential: staticControllerCredential,
		claimRepository:      acmeWidgets,
		log:                  slog.New(slog.DiscardHandler),
		tracked:              map[string]*trackedProcess{},
		writeBundle:          ghconfig.WriteBundle,
	}
	bundle, err := staticCredential(context.Background(), "", claim.RoleImplementer, repo)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ghconfig.WriteBundle(runtime.GHConfigDir(r.stateDir, token), bundle, r.pane.Modes()); err != nil {
		t.Fatal(err)
	}
	r.track(old, "LEGION-48", repo, "acme", claim.RoleImplementer)
	return r, old, next, repo
}

func replaceCredentialPane(ctx context.Context, r *Runtime, old, next runtime.Locator, repo ghrepo.Repository) error {
	r.untrack(old)
	bundle, err := staticCredential(ctx, "", claim.RoleTester, repo)
	if err != nil {
		return err
	}
	if _, err := ghconfig.WriteBundle(runtime.GHConfigDir(r.stateDir, next.Claim), bundle, r.pane.Modes()); err != nil {
		return err
	}
	r.track(next, "LEGION-48", repo, "acme", claim.RoleTester)
	return nil
}

func wantTesterCredential(t *testing.T, r *Runtime, token claim.Token) {
	t.Helper()
	if got, want := readHostsToken(t, ghconfig.Dir(runtime.GHConfigDir(r.stateDir, token), "acme")), staticOwnerToken(claim.RoleTester, "acme"); got != want {
		t.Fatalf("the relaunched pane's hosts.yml holds %q, want the tester's %q", got, want)
	}
}
