package tmux

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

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
// A claim with no watched pane receives no write. Its next launch writes its files.
// A controller with no GitHub owner (runtime.ErrNoGitHubOwner) has no gh files and receives no write.
// A controller's bundle uses its pane's default owner (withPaneGHDefault).
// Launched panes keep the recorded owner. Adopted panes use the owner from their process's launch environment.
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
		if role == claim.RoleController {
			if entry, err = r.withPaneGHDefault(entry); err != nil {
				return err
			}
		}
		bundle, credential, err := r.paneBundle(ctx, r.newGitHubBundles(), entry, role)
		if err != nil || !credential {
			return err
		}
		_, watched, err := r.writeWatchedBundle(ctx, entry, runtime.GHConfigDir(r.stateDir, token), bundle, role)
		if err != nil || watched {
			return err
		}
	}
}

// SlotHoldsCredential reads hosts.yml from the watched pane's GH_CONFIG_DIR (withPaneGHDefault).
// Launched panes keep entry.ghDefault. Adopted panes use their process's launch directory, never a later bundle's default.
// It answers nil when that file holds the token of role's App's bundle.
// It builds the bundle before taking the launch lock.
// It reads the file under that lock only while the runtime still watches the pane.
//
// If a launch replaced the pane, it reads the new pane and builds its bundle again.
// A token mismatch, no watched pane, or an adopted process that ended returns ErrSlotCredentialPending.
// A context that ends before the second build also returns ErrSlotCredentialPending.
// File-read failures and missing or invalid adopted directory metadata return their own errors.
// A controller with no GitHub owner (runtime.ErrNoGitHubOwner) has no gh files to hold, as at launch.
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
		entry, err := r.withPaneGHDefault(entry)
		if err != nil {
			return err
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
	if entry.issue == "" {
		inc, err := parseIncarnation(entry.locator.Incarnation)
		if err != nil {
			return "", true, err
		}
		current, err := r.incarnationCurrent(inc)
		if err != nil {
			return "", true, err
		}
		if !current {
			return "", true, runtime.ErrSlotCredentialPending
		}
	}
	token, err = ghconfig.DirToken(dir)
	return token, true, err
}

// withPaneGHDefault preserves a launch record. For an adopted pane, it resolves only the
// GH_CONFIG_DIR owner. The copy does not change the watch or its adoption-cleanup marker, issue.
func (r *Runtime) withPaneGHDefault(entry trackedProcess) (trackedProcess, error) {
	if entry.issue != "" {
		return entry, nil
	}
	owner, err := r.startedGHDefault(entry)
	entry.ghDefault = owner
	return entry, err
}

// startedGHDefault reads the GH_CONFIG_DIR that panePairs supplied through tmux -e.
// A state and start-tick check after the read binds the environment to the live recorded process.
// The value selects a directory, never a repository or an App.
func (r *Runtime) startedGHDefault(entry trackedProcess) (string, error) {
	token := entry.locator.Claim
	inc, err := parseIncarnation(entry.locator.Incarnation)
	if err != nil {
		return "", fmt.Errorf("locator %s: %w", token, err)
	}
	environ, readErr := r.readProc(fmt.Sprintf("/proc/%d/environ", inc.pid))
	current, err := r.incarnationCurrent(inc)
	if err != nil {
		return "", fmt.Errorf("read the process of the pane of %s: %w", token, err)
	}
	if !current {
		return "", runtime.ErrSlotCredentialPending
	}
	if readErr != nil {
		if processGone(readErr) {
			return "", runtime.ErrSlotCredentialPending
		}
		return "", fmt.Errorf("read the environment of the pane of %s: %w", token, readErr)
	}
	dir, err := environValue(environ, "GH_CONFIG_DIR")
	if err != nil {
		return "", fmt.Errorf("the pane of %s: %w", token, err)
	}
	root := runtime.GHConfigDir(r.stateDir, token)
	if dir == root {
		return "", nil // A controller launched without a GitHub owner reads the empty root.
	}
	owner, ok := strings.CutPrefix(dir, root+string(filepath.Separator))
	if !ok || !ghconfig.IsOwner(owner) {
		return "", fmt.Errorf("the pane of %s has no GH_CONFIG_DIR for its gh root or a direct owner directory", token)
	}
	return owner, nil
}

func (r *Runtime) incarnationCurrent(inc incarnation) (bool, error) {
	stat, err := r.readProc(fmt.Sprintf("/proc/%d/stat", inc.pid))
	if err != nil {
		if processGone(err) {
			return false, nil
		}
		return false, err
	}
	ticks, state, err := parseProcStatStartTicks(string(stat))
	if err != nil {
		return false, err
	}
	return state != "Z" && ticks == inc.ticks, nil
}

// environValue scans NUL-delimited entries without splitting or copying the environment.
// It copies only the requested value. Duplicate entries are ambiguous and must be refused.
func environValue(environ []byte, name string) (string, error) {
	var value []byte
	found := false
	for len(environ) > 0 {
		entry := environ
		if end := bytes.IndexByte(environ, 0); end >= 0 {
			entry, environ = environ[:end], environ[end+1:]
		} else {
			environ = nil
		}
		if len(entry) <= len(name) || entry[len(name)] != '=' || string(entry[:len(name)]) != name {
			continue
		}
		if found {
			return "", fmt.Errorf("its process's environment sets %s twice", name)
		}
		value, found = entry[len(name)+1:], true
	}
	if !found {
		return "", fmt.Errorf("its process's environment sets no %s", name)
	}
	return string(value), nil
}
