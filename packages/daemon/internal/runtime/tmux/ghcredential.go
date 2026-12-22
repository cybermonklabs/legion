package tmux

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// gitHubRefreshInterval is how often refreshGitHubCredentials walks the tracked panes. The token
// source the daemon's bundles are built over (Options.GitHubBundles, an appauth.Manager) holds
// each App's lease and re-mints it as the lease nears its expiry, so most ticks render the
// hosts.yml the pane's directory already holds and write nothing; a minute keeps the time a
// role's gh runs on a token the daemon has already replaced short against an installation
// token's hour, at one file read per tracked pane.
const gitHubRefreshInterval = time.Minute

// refreshGitHubCredentialsEvery runs refreshGitHubCredentials every interval until ctx ends: the
// sweep's lifetime (Observe), so panes are refreshed exactly while they are watched.
func (r *Runtime) refreshGitHubCredentialsEvery(ctx context.Context, interval time.Duration) {
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			r.refreshGitHubCredentials(ctx)
		}
	}
}

// refreshGitHubCredentials brings the gh bundle of every tracked pane to the current render of its
// role's GitHub credential, so the pane's gh (the `legion gh` wrapper's real gh) and the clone's
// `legion git-credential` helper read the tokens the daemon holds now. It walks a snapshot of the
// watch (trackedProcesses) and takes each pane's role from its launch or stored claim (paneRole).
// It skips a pane whose role it cannot determine. It renders a tree pane's credential for its
// own repository: the one its launch built the gh bundle for, whose directory (ghconfig.RouteDir) is
// the bundle's default, recorded on the tracked entry. For a tree pane adopted after a restart,
// whose launch the runtime never saw, the repository is the one the claim's issue works, read
// from the daemon's own state (Options.ClaimRepository).
//
// The controller's bundle is fetched by owner instead (Options.ControllerCredential), the default
// its launch recorded: it works no repository, so a bundle asked for by repository would take its
// default from the first owner the project serves, sorted, and a project that gained an owner
// sorting before the recorded one would move the default away from the directory the pane's
// GH_CONFIG_DIR was fixed at. An adopted controller, whose launch this runtime never saw, records
// no owner and asks for none, which is the first owner, as its launch took it.
//
// Nothing under the pane's gh directory, which the pane's own user can write, decides a repository
// or an owner, and a bundle's default owner, the directory GH_CONFIG_DIR names, is never minting
// authority. It rewrites only the directories whose hosts.yml differs (ghconfig.WriteBundle),
// and only if the pane is still watched when it takes the launch lock (writeWatchedBundle).
// A repository that cannot be read, a
// render that fails, or a render whose default is not the directory the pane's own repository
// routes to by the bundle's pairs (ghconfig.RouteDir, which the bundle's default is chosen by:
// the repository's owner, or the owner a configured pair moved it to) is logged and the pane
// keeps its last tokens until the next tick. A controller whose project has
// no GitHub owner to mint for (runtime.ErrNoGitHubOwner) launched with gh acting as nobody, its
// gh directory empty, and has nothing to refresh: it is passed over without a word, as the
// sandbox runtime passes over such a controller's pod. A runtime with no bundle source
// (Options.GitHubBundles nil: a daemon with no GitHub Apps) wrote no pane any gh files, so it
// has nothing to refresh.
//
// A pane whose role names no App on its claim's issue — a role that neither Legion, the deployment
// nor that issue's plan defines (appauth.ErrRoleNotDefined), of a claim whose pane still runs — is
// passed over without a word too, and its lease expires without another mint; logged, the refusal
// would recur at every tick for the pane's life. A pane of a role that issue's plan defines names
// the App of its type there.
//
// The walk builds each bundle once: it takes one memo from the daemon's source
// (Options.GitHubBundles), which answers from the App role the pane's claim role runs as on its
// issue (appauth.RoleApps.Of) and the pane's repository alone, and each build opens with a live
// read of every page of its App's installations under a fresh JWT (appauth.GitHubBundles' mint), so
// the panes of one issue running as one App cost the tick one read rather than one apiece. The
// memo is the walk's and is dropped at its end, so every tick reads GitHub for what its bundles
// hold (INFRA-2543 R2).
//
// A pane's bundle is asked for on its claim's issue, whose plan can define the pane's role and
// then decides its App: the issue the launch recorded, or, for a pane this runtime adopted, the
// issue key its claim's token names (claim.Token.IssueKey), which is exact.
//
// The owner of an issue holds the App of the role the daemon's rule names (ownerSlotRole), not the
// one its pane runs as, so the App the daemon wrote for a step stays through it. Its write lands
// only while the rule still names that role under the launch lock, so a tick that read the rule
// before a newer act wrote the pane's files writes nothing.
func (r *Runtime) refreshGitHubCredentials(ctx context.Context) {
	if r.newGitHubBundles == nil {
		return
	}
	bundles := r.newGitHubBundles()
	for _, entry := range r.trackedProcesses() {
		token := entry.locator.Claim
		role, err := r.paneRole(ctx, entry)
		refreshFailed := func(err error) {
			r.log.Warn("tmux runtime: github credential refresh failed", "claim", token, "role", role, "err", err)
		}
		if err != nil {
			refreshFailed(err)
			continue
		}
		if role == "" {
			continue
		}
		app, owner, err := r.ownerSlotRole(ctx, token, role)
		if err != nil {
			refreshFailed(err)
			continue
		}
		var bundle ghconfig.Bundle
		if role == claim.RoleController {
			bundle, err = r.controllerCredential(ctx, entry.ghDefault)
		} else {
			bundle, err = r.treePaneBundle(ctx, bundles, entry, app)
		}
		if role == claim.RoleController && errors.Is(err, runtime.ErrNoGitHubOwner) {
			continue
		}
		if errors.Is(err, appauth.ErrRoleNotDefined) {
			continue
		}
		if err != nil {
			refreshFailed(err)
			continue
		}
		root := runtime.GHConfigDir(r.stateDir, token)
		var stands func() (bool, error)
		if owner {
			stands = func() (bool, error) {
				now, _, err := r.ownerSlotRole(ctx, token, role)
				return now == app, err
			}
		}
		changed, err := r.writeWatchedBundle(entry, root, bundle, stands)
		if err != nil {
			refreshFailed(fmt.Errorf("write the github credential: %w", err))
			continue
		}
		if len(changed) > 0 {
			written := bundle.Dirs[bundle.Default]
			r.log.Info("tmux runtime: github credential refreshed", "claim", token, "role", app, "app", written.App,
				"expiresAt", written.ExpiresAt, "dirs", changed)
		}
	}
}

// writeWatchedBundle checks the pane under the launch lock and keeps that lock through the
// refresh write. It does not write if the pane is no longer watched, so a relaunch that
// already replaced the pane keeps its files. A relaunch that starts after the check waits
// for the refresh, then writes its own files last. stands, where set, is asked under the lock
// too, and the write is made only while it answers true.
func (r *Runtime) writeWatchedBundle(entry trackedProcess, root string, bundle ghconfig.Bundle, stands func() (bool, error)) ([]string, error) {
	r.launchMu.Lock()
	defer r.launchMu.Unlock()
	r.trackedMu.Lock()
	watched, ok := r.tracked[entry.locator.Incarnation]
	r.trackedMu.Unlock()
	if !ok || watched.locator.Claim != entry.locator.Claim {
		return nil, nil
	}
	if stands != nil {
		if valid, err := stands(); err != nil || !valid {
			return nil, err
		}
	}
	return r.writeBundle(root, bundle, r.pane.Modes())
}

// ownerSlotRole is the role whose App the pane of token holds, where role is the role it runs
// as, and true where the daemon's rule names it (Options.SlotAppRole): the pane of an issue's
// owner. Every other pane, and every pane where no rule is set, holds role's App, and answers false.
func (r *Runtime) ownerSlotRole(ctx context.Context, token claim.Token, role claim.Role) (claim.Role, bool, error) {
	if r.ownerApp == nil || role == claim.RoleController {
		return role, false, nil
	}
	app, owner, err := r.ownerApp(ctx, token)
	if err != nil {
		return role, false, fmt.Errorf("the App role of the owner's slot: %w", err)
	}
	if !owner {
		return role, false, nil
	}
	return app, true, nil
}

// paneRole uses the role the pane was launched as. If this runtime only adopted the pane,
// it asks for the stored role instead. The controller's token already identifies its role.
func (r *Runtime) paneRole(ctx context.Context, entry trackedProcess) (claim.Role, error) {
	token := entry.locator.Claim
	if token.IsController() {
		return claim.RoleController, nil
	}
	if entry.role != "" {
		return entry.role, nil
	}
	if _, _, named := token.Cut(); !named {
		return "", nil
	}
	role, err := r.claimRole(ctx, token)
	if err != nil {
		return "", fmt.Errorf("the claim's role: %w", err)
	}
	return role, nil
}

func (r *Runtime) treePaneBundle(ctx context.Context, bundles *appauth.Bundles, entry trackedProcess, role claim.Role) (ghconfig.Bundle, error) {
	issue, repo := entry.issue, entry.ghRepo
	if issue == "" {
		var err error
		issue, _ = entry.locator.Claim.IssueKey()
		repo, err = r.claimRepository(ctx, entry.locator.Claim)
		if err != nil {
			return ghconfig.Bundle{}, fmt.Errorf("the claim's repository: %w", err)
		}
	}
	bundle, err := bundles.Bundle(ctx, issue, role, repo)
	if err != nil {
		return ghconfig.Bundle{}, err
	}
	if !repo.IsZero() {
		if routed, _, _ := ghconfig.RouteDir(bundle.Pairs, repo.Owner(), repo.Name()); bundle.Default != routed {
			return ghconfig.Bundle{}, fmt.Errorf("the credential's default owner %s is not the pane's own owner %s", bundle.Default, routed)
		}
	}
	return bundle, nil
}

func (r *Runtime) WriteSlotCredential(ctx context.Context, loc runtime.Locator, role claim.Role, stands func(context.Context) (bool, error)) error {
	return r.withSlotCredential(ctx, loc, role, func(root, _ string, bundle ghconfig.Bundle) error {
		if stands != nil {
			valid, err := stands(ctx)
			if err != nil {
				return err
			}
			if !valid {
				return runtime.ErrSlotCredentialPending
			}
		}
		_, err := r.writeBundle(root, bundle, r.pane.Modes())
		return err
	})
}

func (r *Runtime) SlotHoldsCredential(ctx context.Context, loc runtime.Locator, role claim.Role) error {
	return r.withSlotCredential(ctx, loc, role, func(root, owner string, bundle ghconfig.Bundle) error {
		expected, err := ghconfig.TokenFromHosts([]byte(bundle.Dirs[owner].Hosts))
		if err != nil {
			return err
		}
		held, err := ghconfig.DirToken(ghconfig.Dir(root, owner))
		if err != nil {
			return err
		}
		if held != expected {
			return runtime.ErrSlotCredentialPending
		}
		return nil
	})
}

// withSlotCredential resolves the pane's repository before minting, and checks the pane's
// incarnation under the launch lock before reading or changing the files it uses.
func (r *Runtime) withSlotCredential(ctx context.Context, loc runtime.Locator, role claim.Role,
	use func(root, owner string, bundle ghconfig.Bundle) error) error {
	if r.newGitHubBundles == nil {
		return nil
	}
	pane, inc, err := r.paneOf(loc)
	if err != nil {
		return err
	}
	read := func() (trackedProcess, bool) {
		r.trackedMu.Lock()
		defer r.trackedMu.Unlock()
		entry := r.tracked[loc.Incarnation]
		if entry == nil || entry.locator.Claim != loc.Claim || entry.locator.Tmux == nil || entry.locator.Tmux.Pane != pane {
			return trackedProcess{}, false
		}
		return *entry, true
	}
	entry, found := read()
	if !found {
		return runtime.ErrSlotCredentialPending
	}
	bundle, err := r.treePaneBundle(ctx, r.newGitHubBundles(), entry, role)
	if err != nil {
		return err
	}
	r.launchMu.Lock()
	defer r.launchMu.Unlock()
	if _, found := read(); !found {
		return runtime.ErrSlotCredentialPending
	}
	actual, err := r.verifyPane(ctx, pane, inc)
	if err != nil {
		return err
	}
	if !actual.verified() {
		return runtime.ErrSlotCredentialPending
	}
	root := runtime.GHConfigDir(r.stateDir, loc.Claim)
	owner := entry.ghDefault
	if entry.issue == "" {
		owner, err = r.adoptedGHOwner(inc, root)
		if err != nil {
			return err
		}
		// A pane could disappear while /proc was read. Do not treat its successor's files as proof.
		actual, err = r.verifyPane(ctx, pane, inc)
		if err != nil {
			return err
		}
		if !actual.verified() {
			return runtime.ErrSlotCredentialPending
		}
	}
	if _, served := bundle.Dirs[owner]; !served || owner == "" {
		return fmt.Errorf("the GitHub App has no credential for the pane's configured owner")
	}
	return use(root, owner, bundle)
}

func (r *Runtime) adoptedGHOwner(inc incarnation, root string) (string, error) {
	data, err := r.readProc(fmt.Sprintf("/proc/%d/environ", inc.pid))
	if processGone(err) {
		return "", runtime.ErrSlotCredentialPending
	}
	if err != nil {
		return "", err
	}
	var value []byte
	for len(data) > 0 {
		var entry []byte
		entry, data, _ = bytes.Cut(data, []byte{0})
		if dir, ok := bytes.CutPrefix(entry, []byte("GH_CONFIG_DIR=")); ok {
			if value != nil {
				return "", fmt.Errorf("the pane declares GH_CONFIG_DIR twice")
			}
			value = dir
		}
	}
	owner, ok := strings.CutPrefix(string(value), root+string(filepath.Separator))
	if !ok || !ghconfig.IsOwner(owner) {
		return "", fmt.Errorf("the pane's GH_CONFIG_DIR is not a direct owner directory in its GitHub slot")
	}
	return owner, nil
}
