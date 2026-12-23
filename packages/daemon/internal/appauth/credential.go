package appauth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

var ErrDefaultOwnerNotInstalled = errors.New("is no owner the controller's App is installed on")

type RoleCredential func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error)

func GitHubCredential(source Source, served func(ghrepo.Repository) bool, renames ghrepo.Renames,
	installed *Installed, left *LeftOut, apps RoleApps, log *slog.Logger) RoleCredential {
	mint := mintAs(source, served, renames, installed, left, log)
	names := leaseRoleNames(source)
	return func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
		app, leaseRole, err := apps.lease(ctx, issue, role, names)
		if err != nil {
			return ghconfig.Bundle{}, err
		}
		return mint(withLeaseRole(ctx, leaseRole), app, issue, role, repo)
	}
}

type appMint func(ctx context.Context, app AppRole, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error)

func mintAs(source Source, served func(ghrepo.Repository) bool, renames ghrepo.Renames,
	installed *Installed, left *LeftOut, log *slog.Logger) appMint {
	return func(ctx context.Context, app AppRole, _ string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
		layout, err := installedLayout(ctx, source, app, role, served, renames, installed, repo)
		if err != nil {
			return ghconfig.Bundle{}, err
		}
		return mintBundle(ctx, source, app, role, false, layout.dflt, layout, left, log)
	}
}

func GitHubBundles(source Source, served func(ghrepo.Repository) bool, renames ghrepo.Renames,
	installed *Installed, left *LeftOut, apps RoleApps, log *slog.Logger) func() *Bundles {
	names := leaseRoleNames(source)
	return func() *Bundles {
		walk := &walkInstallations{Source: source, names: names, read: map[AppRole][]string{}}
		bundles := memosOver(mintAs(walk, served, renames, installed, left, log), apps)()
		bundles.names = names
		return bundles
	}
}

type walkInstallations struct {
	Source
	names func(AppRole) bool
	read  map[AppRole][]string
}

func (w *walkInstallations) InstalledOwners(ctx context.Context, role AppRole) ([]string, error) {
	if w.names == nil || !w.names(role) {
		return w.Source.InstalledOwners(ctx, role)
	}
	if owners, held := w.read[role]; held {
		return slices.Clone(owners), nil
	}
	owners, err := w.Source.InstalledOwners(ctx, role)
	if err != nil {
		return nil, err
	}
	w.read[role] = slices.Clone(owners)
	return owners, nil
}

func BundlesOf(credential RoleCredential) func() *Bundles { return BundlesOver(credential, RoleApps{}) }

func BundlesOver(credential RoleCredential, apps RoleApps) func() *Bundles {
	return memosOver(func(ctx context.Context, _ AppRole, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
		return credential(ctx, issue, role, repo)
	}, apps)
}

func memosOver(mint appMint, apps RoleApps) func() *Bundles {
	return func() *Bundles {
		return &Bundles{mint: mint, apps: apps, built: map[bundleKey]ghconfig.Bundle{}}
	}
}

type Bundles struct {
	mint  appMint
	apps  RoleApps
	names func(AppRole) bool
	built map[bundleKey]ghconfig.Bundle
}

type bundleKey struct {
	app       AppRole
	leaseRole string
	repo      string
}

func (b *Bundles) Bundle(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
	app, leaseRole, err := b.apps.lease(ctx, issue, role, b.names)
	if err != nil {
		return ghconfig.Bundle{}, err
	}
	key := bundleKey{app: app, leaseRole: leaseRole, repo: strings.ToLower(repo.String())}
	if built, held := b.built[key]; held {
		return built, nil
	}
	built, err := b.mint(withLeaseRole(ctx, leaseRole), app, issue, role, repo)
	if err != nil {
		return ghconfig.Bundle{}, err
	}
	b.built[key] = built
	return built, nil
}

func ControllerCredential(source Source, served func(ghrepo.Repository) bool, renames ghrepo.Renames,
	installed *Installed, left *LeftOut, log *slog.Logger) runtime.ControllerCredential {
	return func(ctx context.Context, defaultOwner string) (ghconfig.Bundle, error) {
		appRole, err := AppRoleFor(claim.RoleController, Planned{})
		if err != nil {
			return ghconfig.Bundle{}, err
		}
		owners, err := source.InstalledOwners(ctx, appRole)
		if err != nil {
			return ghconfig.Bundle{}, fmt.Errorf("read the owners the %s App is installed on for %s: %w", appRole, claim.RoleController, err)
		}
		if defaultOwner != "" {
			installed.record(appRole, owners)
		}
		layout, err := bundleDirs(owners, served, renames, ghrepo.Repository{})
		if err != nil {
			return ghconfig.Bundle{}, err
		}
		owner := strings.ToLower(defaultOwner)
		if owner != "" && !ghconfig.IsOwner(owner) {
			return ghconfig.Bundle{}, noDirectoryName(owner)
		}
		if owner != "" && !layout.owners[owner] {
			return ghconfig.Bundle{}, fmt.Errorf("the controller's default owner %q %w", owner, ErrDefaultOwnerNotInstalled)
		}
		bundle, err := mintBundle(ctx, source, appRole, claim.RoleController, true, owner, layout, left, log)
		if owner == "" && (err == nil || len(layout.owners) == 0) {
			installed.record(appRole, owners)
		}
		return bundle, err
	}
}

func installedLayout(ctx context.Context, installations OwnerInstallations, appRole AppRole, role claim.Role,
	served func(ghrepo.Repository) bool, renames ghrepo.Renames, installed *Installed, repo ghrepo.Repository) (bundleLayout, error) {
	owners, err := installations.InstalledOwners(ctx, appRole)
	if err != nil {
		return bundleLayout{}, fmt.Errorf("read the owners the %s App is installed on for %s: %w", appRole, role, err)
	}
	installed.record(appRole, owners)
	return bundleDirs(owners, served, renames, repo)
}

type LeftOut struct {
	mu   sync.Mutex
	dirs map[AppRole]map[string]bool
}

func NewLeftOut() *LeftOut { return &LeftOut{dirs: map[AppRole]map[string]bool{}} }

func (l *LeftOut) record(role AppRole, dir string, left bool) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !left {
		delete(l.dirs[role], dir)
		return
	}
	if l.dirs == nil {
		l.dirs = map[AppRole]map[string]bool{}
	}
	if l.dirs[role] == nil {
		l.dirs[role] = map[string]bool{}
	}
	l.dirs[role][dir] = true
}

func (l *LeftOut) left(dir string, roles []AppRole) bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, role := range roles {
		if l.dirs[role][dir] {
			return true
		}
	}
	return false
}

type Installed struct {
	mu     sync.Mutex
	owners map[AppRole][]string
	proved map[AppRole][]string
}

func NewInstalled() *Installed {
	return &Installed{owners: map[AppRole][]string{}, proved: map[AppRole][]string{}}
}

func (i *Installed) record(role AppRole, owners []string) {
	if i == nil {
		return
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.owners == nil {
		i.owners = map[AppRole][]string{}
	}
	i.owners[role] = slices.Clone(owners)
}

func (i *Installed) RecordProof(role AppRole, owners []string) {
	if i == nil {
		return
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.proved == nil {
		i.proved = map[AppRole][]string{}
	}
	i.proved[role] = slices.Clone(owners)
}

func (i *Installed) Owners(role AppRole) ([]string, bool) {
	if i == nil {
		return nil, false
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	owners, read := i.lastRead(role, true)
	return slices.Clone(owners), read
}

func (i *Installed) lastRead(role AppRole, proofs bool) ([]string, bool) {
	if owners, built := i.owners[role]; built || !proofs {
		return owners, built
	}
	owners, proved := i.proved[role]
	return owners, proved
}

func (i *Installed) shared(roles []AppRole, proofs bool) ([]string, bool) {
	if i == nil {
		return nil, false
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	var shared []string
	for at, role := range roles {
		owners, read := i.lastRead(role, proofs)
		if !read {
			return nil, false
		}
		if at == 0 {
			shared = slices.Clone(owners)
			continue
		}
		shared = slices.DeleteFunc(shared, func(owner string) bool { return !slices.Contains(owners, owner) })
	}
	return shared, true
}

func GitHubDirs(served func(ghrepo.Repository) bool, renames ghrepo.Renames, installed *Installed, left *LeftOut, roles []AppRole, repo ghrepo.Repository) []string {
	return gitHubDirs(served, renames, installed, left, roles, repo, false)
}

func AddressingDirs(served func(ghrepo.Repository) bool, renames ghrepo.Renames, installed *Installed, left *LeftOut, roles []AppRole, repo ghrepo.Repository) []string {
	return gitHubDirs(served, renames, installed, left, roles, repo, true)
}

func gitHubDirs(served func(ghrepo.Repository) bool, renames ghrepo.Renames, installed *Installed, left *LeftOut, roles []AppRole, repo ghrepo.Repository, proofs bool) []string {
	owners, read := installed.shared(roles, proofs)
	if !read {
		return nil
	}
	layout, err := bundleDirs(owners, served, renames, repo)
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(layout.dirs))
	for _, dir := range layout.dirs {
		if left.left(dir.name, roles) {
			continue
		}
		names = append(names, dir.name)
	}
	return names
}

type dirLease struct {
	read  bool
	owner string
}

func (d dirLease) scope(role AppRole) scope { return leaseScope(d.read, role, d.owner) }

func (d dirLease) mint(ctx context.Context, tokens Tokens, role AppRole) (Lease, error) {
	if d.read {
		return tokens.ReadToken(ctx, role, d.owner)
	}
	return tokens.Token(ctx, role, d.owner)
}

func mintBundle(ctx context.Context, tokens Tokens, appRole AppRole, role claim.Role, read bool, dflt string, layout bundleLayout, left *LeftOut, log *slog.Logger) (ghconfig.Bundle, error) {
	if len(layout.owners) == 0 {
		return ghconfig.Bundle{}, fmt.Errorf("the %s App for %s: %w", appRole, role, runtime.ErrNoGitHubOwner)
	}
	bundle := ghconfig.Bundle{Dirs: make(map[string]ghconfig.Rendered, len(layout.dirs)), Pairs: layout.pairs}
	how := ""
	if read {
		how = "read-only "
	}
	own := layout.lease(dflt, read).scope(appRole)
	minted := make(map[scope]ghconfig.Rendered, len(layout.dirs))
	failed := map[scope]error{}
	var failures []error
	for _, name := range layout.refused {
		failures = append(failures, noDirectoryName(name))
	}
	for _, dir := range layout.dirs {
		hold := dirLease{read: read, owner: dir.owner}
		key := hold.scope(appRole)
		if _, done := minted[key]; !done && failed[key] == nil {
			rendered, err := dirEntry(ctx, tokens, appRole, hold)
			if err != nil {
				named := fmt.Errorf("mint the %s%s App lease for %s on %s: %w", how, appRole, role, hold.owner, err)
				if (dflt != "" && key == own) || ctx.Err() != nil || leaveOutReason(err) == "" {
					return ghconfig.Bundle{}, named
				}
				failed[key] = err
				failures = append(failures, named)
			} else {
				minted[key] = rendered
			}
		}
		if entry, held := minted[key]; held {
			bundle.Dirs[dir.name] = entry
		}
	}
	dflt, err := bundleDefault(bundle, appRole, role, dflt, layout, failures)
	if err != nil {
		return ghconfig.Bundle{}, err
	}
	for _, dir := range layout.dirs {
		_, held := bundle.Dirs[dir.name]
		left.record(appRole, dir.name, !held)
		if !held {
			err := failed[dirLease{read: read, owner: dir.owner}.scope(appRole)]
			sayLeftOut(log, appRole, dir.owner, leaveOutReason(err), err)
		}
	}
	for _, name := range layout.refused {
		sayLeftOut(log, appRole, name, noDirectoryReason, noDirectoryName(name))
	}
	bundle.Default = dflt
	return bundle, nil
}

func bundleDefault(bundle ghconfig.Bundle, appRole AppRole, role claim.Role, dflt string, layout bundleLayout, failures []error) (string, error) {
	if dflt != "" {
		return dflt, nil
	}
	for _, dir := range layout.dirs {
		if _, held := bundle.Dirs[dir.name]; held {
			return dir.name, nil
		}
	}
	return "", fmt.Errorf("the %s App's gh bundle for %s holds no owner the App is installed on (%s): %w",
		appRole, role, strings.Join(slices.Sorted(maps.Keys(layout.owners)), ", "), errors.Join(failures...))
}

func dirEntry(ctx context.Context, tokens Tokens, appRole AppRole, hold dirLease) (ghconfig.Rendered, error) {
	lease, err := hold.mint(ctx, tokens, appRole)
	if err != nil {
		return ghconfig.Rendered{}, err
	}
	return ghconfig.RenderInstallation(lease.Token, string(appRole), lease.ExpiresAt, lease.Installation), nil
}

// LaunchFailure is err, the failure of a launch that minted GitHub tokens for its roles, as the
// answer the supervisor acts on. GitHub's refusal of a mint for the owner's installation (an answer
// leaveOutCause reads, or an App installed on no account, runtime.ErrNoGitHubOwner), and a
// token_command the secrets broker refused with a code it calls final (brokerRefused), are
// runtime.CredentialRefused, which holds the launch. GitHub's own trouble (TransientError), with
// the wait its rate limit asked for (rateLimitWait), and a token_command that failed without saying
// which of the two it met (commandFailed), with the wait its stderr names, are
// runtime.CredentialWaits, which waits. Trouble is read first, as leaveOutCause reads it, so an
// error that carries both waits. An error already marked is answered as it is. Every other failure
// is err itself, which the launch is charged for. The daemon marks a launch's failure here where it
// mints: the spec builder (internal/daemon's SpawnSpec), tmux's mintGitHubCredential, and the
// Sandbox runtime's relaunch and leak-check read, since only this package reads its errors.
func LaunchFailure(err error) error {
	var trouble *TransientError
	var failed *commandFailed
	switch {
	case err == nil, errors.As(err, new(*runtime.CredentialRefused)), errors.As(err, new(*runtime.CredentialWaits)):
		return err
	case errors.As(err, &trouble):
		return &runtime.CredentialWaits{Err: err, RetryAfter: rateLimitWait(err)}
	case errors.Is(err, runtime.ErrNoGitHubOwner) || leaveOutReason(err) != "" || errors.As(err, new(*brokerRefused)):
		return &runtime.CredentialRefused{Err: err}
	case errors.As(err, &failed):
		return &runtime.CredentialWaits{Err: err, RetryAfter: failed.retryAfter}
	}
	return err
}

// rateLimitWait is the wait GitHub's rate limit asked for in the answer err carries (AnswerError),
// and zero where that answer is no rate limit or err carries none.
func rateLimitWait(err error) time.Duration {
	var answered *AnswerError
	if errors.As(err, &answered) && answered.Answer != nil && answered.Answer.RateLimited {
		return answered.Answer.RetryAfter
	}
	return 0
}
