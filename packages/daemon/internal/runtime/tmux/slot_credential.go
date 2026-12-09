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

// trackedClaim is the tracked pane process of token's claim, and false where none is tracked.
func (r *Runtime) trackedClaim(token claim.Token) (trackedProcess, bool) {
	for _, entry := range r.trackedProcesses() {
		if entry.locator.Claim == token {
			return entry, true
		}
	}
	return trackedProcess{}, false
}

// paneBundle is the gh bundle of the App of role for entry's pane, built by the same rules as a
// launch and a refresh build it (appauth.Bundles on the pane's claim's issue, so a role a plan
// defines holds the App of its type, and the pane's own repository): the controller's from the
// controller's credential on the pane's recorded default owner, else the bundle of the issue's
// role on the repository the pane was launched for, or, for a pane the daemon adopted at a restart,
// the claim's repository read again. A bundle whose default owner is not the owner the repository
// routes to is refused, since the pane's gh reads that owner's directory. ok is false, with no
// error, for a controller whose gh acts as nobody: there is nothing to write or wait for.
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

// WriteSlotCredential satisfies runtime.SlotCredentials: the pane of token's claim, while it is
// watched, has its gh files written for the App of the role it works as (paneRole, runtime.SlotRole),
// with the bundle the refresh builds for it (paneBundle). The App is minted before the launch lock
// is taken, and the write itself is made under that lock while the pane is still watched
// (writeWatchedBundle), so a pane replaced while the App was minted is read again, not written over
// with the credential of the pane it replaced; a context that ends during such a read is a wait. A
// runtime with no credential function wrote no pane any gh files, and a claim with no tracked pane
// has none to write: its next spawn writes the App runtime.SlotRole answers then.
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

// SlotHoldsCredential satisfies runtime.SlotCredentials: it builds role's App for the tracked pane
// of token's claim (paneBundle, which writes nothing; minting holds no launch lock) and reads, under
// the launch lock every write of the claim's gh directory is made under, the token the hosts.yml
// of the pane's own default owner's directory holds, the directory the pane was launched with
// (startedGHDefault for an adopted pane), never a newer bundle's default. It answers nil where that
// is the bundle's token, so once every write begun before it has landed; and
// runtime.ErrSlotCredentialPending, a wait, while the files hold another token, no pane of the
// claim is tracked, or its process is gone, reused or unreaped. A runtime with no credential
// function, or a controller whose gh acts as nobody, holds nothing to wait for. A read that fails
// and metadata that names no default owner are errors.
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

// watchedDirToken is the token the hosts.yml of dir holds (ghconfig.DirToken, read as a regular
// file and never through a link), read under the launch lock while entry's pane is still watched,
// and false where it is not. For a pane the daemon adopted at a restart, whose launch it did not
// record, the read is made only while the process it tracked is the one that runs
// (incarnationCurrent): a process gone or reused is a wait.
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

// withPaneGHDefault is entry with the default owner its pane's gh reads, the owner a launch
// recorded, else, for a pane the daemon adopted at a restart, the owner its process's environment
// names (startedGHDefault).
func (r *Runtime) withPaneGHDefault(entry trackedProcess) (trackedProcess, error) {
	if entry.issue != "" {
		return entry, nil
	}
	owner, err := r.startedGHDefault(entry)
	entry.ghDefault = owner
	return entry, err
}

// startedGHDefault is the default owner the process of entry's pane was started with, read from its
// environment's GH_CONFIG_DIR while that process is the one the locator records
// (incarnationCurrent), "" for the claim's gh root itself: the launch environment bound to the live
// process. The directory selects no repository and no App minting authority; it names only the
// owner directory the pane's gh reads. A process gone or reused is a wait, and a GH_CONFIG_DIR that
// is neither the claim's gh root nor one owner directory directly beneath it is an error.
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
		return "", nil
	}
	owner, ok := strings.CutPrefix(dir, root+string(filepath.Separator))
	if !ok || !ghconfig.IsOwner(owner) {
		return "", fmt.Errorf("the pane of %s has no GH_CONFIG_DIR for its gh root or a direct owner directory", token)
	}
	return owner, nil
}

// incarnationCurrent says whether the process of inc still runs as the one recorded: its pid's stat
// names the start time inc records and the process is not a zombie. A process gone is not current.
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

// environValue is the value of name in environ, a process's NUL-separated environment, scanned
// without copying the environment; only the value is copied. An environment that sets name twice or
// not at all is an error, since the pane's gh would read an owner the daemon cannot name.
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
