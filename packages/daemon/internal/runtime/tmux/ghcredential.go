package tmux

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/githubrate"

	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghconfig"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

const gitHubRefreshInterval = time.Minute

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

func (r *Runtime) refreshGitHubCredentials(ctx context.Context) {
	if r.newGitHubBundles == nil {
		return
	}
	ctx = githubrate.WithCaller(ctx, runtime.CredentialRefreshCaller)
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
		repo := entry.ghRepo
		var bundle ghconfig.Bundle
		var original *appauth.OutsideTaskLease
		if role == claim.RoleController {
			bundle, err = r.controllerCredential(ctx, entry.ghDefault)
		} else {
			original, err = bundles.ReadOutsideTask(ctx, entry.locator)
			if err == nil && original != nil {
				repo = original.Repository
				bundle, err = bundles.OutsideTaskBundle(ctx, *original)
			} else if err == nil {
				bundle, repo, err = r.refreshPaneBundle(ctx, entry, role, bundles)
			}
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
		if !repo.IsZero() {
			if routed, _, _ := ghconfig.RouteDir(bundle.Pairs, repo.Owner(), repo.Name()); bundle.Default != routed {
				refreshFailed(fmt.Errorf("the credential's default owner %s is not the pane's own owner %s", bundle.Default, routed))
				continue
			}
		}
		root := runtime.GHConfigDir(r.stateDir, token)
		changed, err := r.writeWatchedBundle(ctx, entry, root, bundle, bundles, original)
		if err != nil {
			refreshFailed(fmt.Errorf("write the github credential: %w", err))
			continue
		}
		if len(changed) > 0 {
			written := bundle.Dirs[bundle.Default]
			r.log.Info("tmux runtime: github credential refreshed", "claim", token, "role", role, "app", written.App,
				"expiresAt", written.ExpiresAt, "dirs", changed)
		}
	}
}

func (r *Runtime) refreshPaneBundle(ctx context.Context, entry trackedProcess, role claim.Role, bundles *appauth.Bundles) (ghconfig.Bundle, ghrepo.Repository, error) {
	repo := entry.ghRepo
	var err error
	issue := entry.issue
	if issue == "" {
		token := entry.locator.Claim
		repo, err = r.claimRepository(ctx, token)
		if err != nil {
			return ghconfig.Bundle{}, repo, fmt.Errorf("the claim's repository: %w", err)
		}
		issue, _ = token.IssueKey()
	}
	bundle, err := bundles.Bundle(ctx, issue, role, repo)
	return bundle, repo, err
}

func (r *Runtime) writeWatchedBundle(ctx context.Context, entry trackedProcess, root string, bundle ghconfig.Bundle, bundles *appauth.Bundles, original *appauth.OutsideTaskLease) ([]string, error) {
	r.launchMu.Lock()
	defer r.launchMu.Unlock()
	r.trackedMu.Lock()
	watched, ok := r.tracked[entry.locator.Incarnation]
	r.trackedMu.Unlock()
	if !ok || watched.locator.Claim != entry.locator.Claim {
		return nil, nil
	}
	if original != nil {
		if err := bundles.CheckOutsideTask(ctx, entry.locator, *original); err != nil {
			return nil, err
		}
	}
	return r.writeBundle(root, bundle, r.pane.Modes())
}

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
