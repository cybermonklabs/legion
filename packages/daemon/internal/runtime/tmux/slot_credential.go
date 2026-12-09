package tmux

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

var _ runtime.SlotCredentials = (*Runtime)(nil)

// trackedClaim is the watched pane of token: of the claim's watched panes, the one
// trackedProcesses gives first, with the least incarnation. False where none is watched.
func (r *Runtime) trackedClaim(token claim.Token) (trackedProcess, bool) {
	for _, entry := range r.trackedProcesses() {
		if entry.locator.Claim == token {
			return entry, true
		}
	}
	return trackedProcess{}, false
}

// paneBundle selects a bundle for refreshes, writes and proofs, using the launch's repository or
// an adopted pane's stored repository. The controller asks by its recorded owner instead.
// A controller with no GitHub owner answers false without an error. Tree bundles must keep the
// refresher's routed-owner invariant, even when the pane's launch recorded an older default.
func (r *Runtime) paneBundle(ctx context.Context, bundles *appauth.Bundles, entry trackedProcess, role claim.Role) (ghconfig.Bundle, bool, error) {
	if role == claim.RoleController {
		bundle, err := r.controllerCredential(ctx, entry.ghDefault)
		if errors.Is(err, runtime.ErrNoGitHubOwner) {
			return ghconfig.Bundle{}, false, nil
		}
		return bundle, err == nil, err
	}
	token := entry.locator.Claim
	issue, repo := entry.issue, entry.ghRepo
	if issue == "" {
		issue, _ = token.IssueKey()
		var err error
		repo, err = r.claimRepository(ctx, token)
		if err != nil {
			return ghconfig.Bundle{}, false, fmt.Errorf("the claim's repository: %w", err)
		}
	}
	bundle, err := bundles.Bundle(ctx, issue, role, repo)
	if err != nil {
		return ghconfig.Bundle{}, false, err
	}
	if !repo.IsZero() {
		if routed, _, _ := ghconfig.RouteDir(bundle.Pairs, repo.Owner(), repo.Name()); bundle.Default != routed {
			return ghconfig.Bundle{}, false, fmt.Errorf("the credential's default owner %s is not the pane's own owner %s", bundle.Default, routed)
		}
	}
	return bundle, true, nil
}

// WriteSlotCredential rewrites the gh files of token's watched pane for the App role paneRole
// gives it. It reads the role and builds the bundle before it takes the launch lock, as a launch
// mints before that lock (mintGitHubCredential). So a slow mint holds back no launch. It writes
// under the lock only while the runtime still watches that pane (writeWatchedBundle).
//
// Where a launch replaced the pane meanwhile, it reads the new pane and builds its bundle again.
// So it never writes the old pane's bundle over the new one. A context that ends before that
// second build is ErrSlotCredentialPending.
//
// A claim with no watched pane is written nothing: its next launch writes its files. A controller
// whose project has no GitHub owner (runtime.ErrNoGitHubOwner) has no gh files, as at its launch,
// and is written nothing.
func (r *Runtime) WriteSlotCredential(ctx context.Context, token claim.Token) error {
	if r.newGitHubBundles == nil {
		return nil
	}
	for replaced := false; ; replaced = true {
		if replaced && ctx.Err() != nil {
			return fmt.Errorf("%w: %w", runtime.ErrSlotCredentialPending, ctx.Err())
		}
		entry, ok := r.trackedClaim(token)
		if !ok {
			return nil
		}
		role, err := r.paneRole(ctx, entry)
		if err != nil {
			return err
		}
		bundle, credential, err := r.paneBundle(ctx, r.newGitHubBundles(), entry, role)
		if err != nil || !credential {
			return err
		}
		_, watched, err := r.writeWatchedBundle(entry, runtime.GHConfigDir(r.stateDir, token), bundle)
		if err != nil || watched {
			return err
		}
	}
}

// SlotHoldsCredential reads the hosts.yml in the directory the watched pane's launch recorded
// (entry.ghDefault), not the default of a later bundle. It answers nil when that file holds the
// token of role's App's bundle. It builds the bundle before it takes the launch lock and reads
// the file under the lock only while the runtime still watches that pane.
//
// Where a launch replaced the pane meanwhile, it reads the new pane and builds its bundle again.
// A file holding another token, a claim with no watched pane, or a context that ends before that
// second build is ErrSlotCredentialPending. A file that cannot be read is an error of its own. A
// controller whose project has no GitHub owner (runtime.ErrNoGitHubOwner) has no gh files to
// hold, as at its launch.
func (r *Runtime) SlotHoldsCredential(ctx context.Context, token claim.Token, role claim.Role) error {
	if r.newGitHubBundles == nil {
		return nil
	}
	for replaced := false; ; replaced = true {
		if replaced && ctx.Err() != nil {
			return fmt.Errorf("%w: %w", runtime.ErrSlotCredentialPending, ctx.Err())
		}
		entry, ok := r.trackedClaim(token)
		if !ok {
			return runtime.ErrSlotCredentialPending
		}
		bundle, credential, err := r.paneBundle(ctx, r.newGitHubBundles(), entry, role)
		if err != nil || !credential {
			return err
		}
		owner := entry.ghDefault
		if owner == "" || bundle.Default == "" {
			return fmt.Errorf("the pane of %s records no default GitHub owner", token)
		}
		directory, ok := bundle.Dirs[owner]
		if !ok {
			return fmt.Errorf("the credential holds no directory for the pane's default owner %s", owner)
		}
		want, err := ghconfig.TokenFromHosts([]byte(directory.Hosts))
		if err != nil {
			return err
		}
		held, watched, err := r.watchedDirToken(entry, filepath.Join(runtime.GHConfigDir(r.stateDir, token), owner))
		if err != nil {
			return fmt.Errorf("read the gh credential of %s: %w", token, err)
		}
		if !watched {
			continue
		}
		if held == want {
			return nil
		}
		return runtime.ErrSlotCredentialPending
	}
}

// watchedDirToken is the token of dir's hosts.yml (ghconfig.DirToken), read under the launch lock
// while the runtime still watches entry's pane. Where it no longer does, it reads nothing and
// answers watched false.
func (r *Runtime) watchedDirToken(entry trackedProcess, dir string) (token string, watched bool, err error) {
	r.launchMu.Lock()
	defer r.launchMu.Unlock()
	if !r.watches(entry) {
		return "", false, nil
	}
	token, err = ghconfig.DirToken(dir)
	return token, true, err
}
