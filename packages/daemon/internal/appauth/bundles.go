package appauth

import (
	"context"
	"log/slog"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// GitHubBundles is the daemon's source of every role's gh bundle for a runtime
// (sandbox.Options.GitHubBundles, tmux.Options.GitHubBundles): each call is a fresh memo
// (Bundles) that reads a role's App over apps and mints as that App, as GitHubCredential of these
// arguments does, from one read of that App's installations for the whole walk
// (walkInstallations), and builds the controller's bundle of a refresh from that same read
// (Bundles.Controller). The runtime holds this one value, so the App a walk's memo keys a role by
// is the App it mints that role as.
func GitHubBundles(source Source, served func(ghrepo.Repository) bool, renames ghrepo.Renames,
	installed *Installed, left *LeftOut, apps RoleApps, log *slog.Logger) func() *Bundles {
	return func() *Bundles {
		walk := &walkInstallations{Source: source, read: map[AppRole][]string{}}
		bundles := memosOver(mintAs(walk, served, renames, installed, left, log), apps)()
		bundles.controller = ControllerCredential(walk, served, renames, installed, left, log)
		return bundles
	}
}

// walkInstallations is source with each App's installations read once a walk: an App's first
// read that answers is every later build's of that App in the walk, whatever repository it is
// for, since the owners an App is installed on say nothing of a repository. A read that fails is
// kept by nothing, so the walk's next build of that App reads again. It belongs to one walk's
// memo (GitHubBundles), so the next walk reads afresh, and to that walk's one goroutine, as
// Bundles does.
type walkInstallations struct {
	Source
	read map[AppRole][]string
}

// InstalledOwners answers app's owners from the walk's read of it, reading source the first
// time and after every failure. The slice is shared: installedLayout only reads it.
func (w *walkInstallations) InstalledOwners(ctx context.Context, app AppRole) ([]string, error) {
	if owners, held := w.read[app]; held {
		return owners, nil
	}
	owners, err := w.Source.InstalledOwners(ctx, app)
	if err != nil {
		return nil, err
	}
	w.read[app] = owners
	return owners, nil
}

// BundlesOf is the source of memos over credential for a deployment that defines no role of its
// own and an issue whose plan defines none, each keying a role by the App AppRoleFor gives it
// among Legion's roles: a test's source over a stub of its own. The memo refuses any other role
// (ErrRoleNotDefined) before credential is asked, so a stub that answers a role of the
// deployment's or of a plan's is refused rather than keyed by an App its stub may not mint it as.
func BundlesOf(credential RoleCredential) func() *Bundles { return BundlesOver(credential, RoleApps{}) }

// BundlesOver is the source of memos over credential, each keying a role by the App apps gives it
// on the claim's issue (RoleApps.Of), which must be the App credential answers that role as: a
// test's stub over the roles of a deployment or of a plan that apps names. credential is asked
// with no App, so it reads the role's App as it chooses.
func BundlesOver(credential RoleCredential, apps RoleApps) func() *Bundles {
	return memosOver(func(ctx context.Context, _ AppRole, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
		return credential(ctx, issue, role, repo)
	}, apps)
}

// memosOver is the source of memos over mint, each keying a role by the App apps gives it, which
// it then hands mint: GitHubBundles pairs the daemon's own, and BundlesOver a test's stub.
func memosOver(mint appMint, apps RoleApps) func() *Bundles {
	return func() *Bundles {
		return &Bundles{mint: mint, apps: apps, built: map[bundleKey]ghconfig.Bundle{}}
	}
}

// Bundles holds the gh bundles one walk of a runtime has built, so the walk builds each bundle
// once: a runtime takes one from its source (GitHubBundles) per walk and drops it at the walk's
// end (sandbox's refreshGitHubCredentials and gitHubBundles, tmux's refreshGitHubCredentials), and
// one for each launch's mint of a tmux pane.
//
// The walk shares a successful installation listing across repositories for
// each App role. Bundles remain separate by App role and repository because
// each repository selects its own default owner. A failed read or build is
// not kept. The next role retries it and a new walk starts with no answers.
//
// A controller's bundle is asked for by owner (ControllerCredential), not by role and repository,
// so it is held under no key here: a controller pod and a controller pane hold the one role. A
// refresh builds it from the walk's read all the same (Controller).
type Bundles struct {
	mint  appMint
	apps  RoleApps
	built map[bundleKey]ghconfig.Bundle
	// controller is ControllerCredential over the walk's read of the installations, for a memo of
	// the daemon's own (GitHubBundles), and nil for one over a test's stub, which reads none.
	controller runtime.ControllerCredential
}

// Controller is the controller's credential for a refresh in this walk: over a memo of the
// daemon's own, ControllerCredential built from the walk's one read of each App's installations,
// so the controller, which acts as the review App, reads none of its own where the walk read that
// App already, and keeps its read lease, its default owner and its refusals as ever. Over a memo
// of a test's stub (BundlesOf, BundlesOver) it is credential, the runtime's own.
func (b *Bundles) Controller(credential runtime.ControllerCredential) runtime.ControllerCredential {
	if b.controller == nil {
		return credential
	}
	return b.controller
}

// bundleKey is what one bundle of a walk is held under: the App role it is minted as and the
// repository it is built for, lowercased as GitHub compares a repository's two halves. The App is
// the one the ask read (RoleApps.Of), which the build mints as, and nothing read back from the
// bundle it built.
type bundleKey struct {
	app  AppRole
	repo string
}

// Bundle is role's gh bundle for repo on issue, the claim's issue key, built once per App role and
// repository of the walk: a role of the deployment is held under the App its setting names, and a
// role the issue's plan defines under the App of its type there, which wins for a name it defines,
// each beside Legion's roles of that App; a role nothing defines is RoleApps.Of's error before
// anything is minted. The memo reads the role's App once per ask (RoleApps.Of), in a transaction
// of its own (RoleApps.Plan), and mints with that App, reading no plan again: a bundle is held
// under the App it was minted as, and a version of the plan taken during the build changes nothing
// of it. A walk is one goroutine, so the memo needs no lock of its own.
func (b *Bundles) Bundle(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
	app, err := b.apps.Of(ctx, issue, role)
	if err != nil {
		return ghconfig.Bundle{}, err
	}
	key := bundleKey{app: app, repo: strings.ToLower(repo.String())}
	if built, held := b.built[key]; held {
		return built, nil
	}
	built, err := b.mint(ctx, app, issue, role, repo)
	if err != nil {
		return ghconfig.Bundle{}, err
	}
	b.built[key] = built
	return built, nil
}
