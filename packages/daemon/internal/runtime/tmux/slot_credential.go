package tmux

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

var _ runtime.SlotCredentials = (*Runtime)(nil)

// trackedClaim is the watched pane of token: of the claim's watched panes, the one
// trackedProcesses gives first, with the least incarnation. False where none is watched.
func (r *Runtime) trackedClaim(token claim.Token) (trackedProcess, bool) {
	r.trackedMu.Lock()
	defer r.trackedMu.Unlock()
	var found *trackedProcess
	for _, entry := range r.tracked {
		if entry.locator.Claim == token && (found == nil || entry.locator.Incarnation < found.locator.Incarnation) {
			found = entry
		}
	}
	if found == nil {
		return trackedProcess{}, false
	}
	return *found, true
}

// paneBundle is the gh bundle of role's App for the pane, asked for as the refresher asks for it
// (refreshGitHubCredentials). The controller's is asked for by the default owner its launch
// recorded (Options.ControllerCredential). A tree pane's is asked for on the issue and repository
// its launch recorded or, for a pane this runtime adopted, on the claim's issue and its stored
// repository.
func (r *Runtime) paneBundle(ctx context.Context, entry trackedProcess, role claim.Role) (ghconfig.Bundle, error) {
	if role == claim.RoleController {
		return r.controllerCredential(ctx, entry.ghDefault)
	}
	token := entry.locator.Claim
	issue, repo := entry.issue, entry.ghRepo
	if issue == "" {
		issue, _ = token.IssueKey()
		var err error
		repo, err = r.claimRepository(ctx, token)
		if err != nil {
			return ghconfig.Bundle{}, err
		}
	}
	return r.newGitHubBundles().Bundle(ctx, issue, role, repo)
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
		bundle, err := r.paneBundle(ctx, entry, role)
		if role == claim.RoleController && errors.Is(err, runtime.ErrNoGitHubOwner) {
			return nil
		}
		if err != nil {
			return err
		}
		_, watched, err := r.writeWatchedBundle(entry, runtime.GHConfigDir(r.stateDir, token), bundle)
		if err != nil || watched {
			return err
		}
	}
}

// SlotHoldsCredential reads the hosts.yml of the default owner's directory in token's watched
// pane's gh files as a regular file (ghconfig.DirToken). It answers nil when that file holds the
// token of role's App's bundle. It builds the bundle before it takes the launch lock. It reads the
// file under the lock only while the runtime still watches that pane.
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
		bundle, err := r.paneBundle(ctx, entry, role)
		if role == claim.RoleController && errors.Is(err, runtime.ErrNoGitHubOwner) {
			return nil
		}
		if err != nil {
			return err
		}
		if bundle.Default == "" {
			return nil
		}
		want, err := ghconfig.TokenFromHosts([]byte(bundle.Dirs[bundle.Default].Hosts))
		if err != nil {
			return err
		}
		held, watched, err := r.watchedDirToken(entry, filepath.Join(runtime.GHConfigDir(r.stateDir, token), bundle.Default))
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
