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

type RepositoryLeaseRole struct {
	App     AppRole `json:"app"`
	Profile string  `json:"profile"`
}

type OutsideTaskLease struct {
	Repository ghrepo.Repository
	Role       claim.Role
	Planned    Planned
	BindingID  string
}

type OutsideTaskLeaseReader func(context.Context, runtime.Locator) (*OutsideTaskLease, error)

func (s OutsideTaskLease) RepositoryRole() (RepositoryLeaseRole, error) {
	return repositoryRole(s.Role, s.Planned)
}

func (a RoleApps) RepositoryRole(ctx context.Context, issue string, role claim.Role) (RepositoryLeaseRole, error) {
	planned, err := a.planned(ctx, issue, role)
	if err != nil {
		return RepositoryLeaseRole{}, err
	}
	return repositoryRole(role, planned)
}

func repositoryRole(role claim.Role, planned Planned) (RepositoryLeaseRole, error) {
	app, err := AppRoleFor(role, planned)
	if err != nil {
		return RepositoryLeaseRole{}, err
	}
	profile, err := LeaseRoleFor(role, planned)
	if err != nil {
		return RepositoryLeaseRole{}, err
	}
	return RepositoryLeaseRole{App: app, Profile: profile}, nil
}

type RepositoryCredential func(context.Context, RepositoryLeaseRole, ghrepo.Repository) (ghconfig.Bundle, error)

// RepositoryTokens mints a write lease limited to the named repository.
type RepositoryTokens interface {
	RepositoryToken(context.Context, RepositoryLeaseRole, ghrepo.Repository) (Lease, error)
}


func GitHubRepositoryCredential(source Source, serving func(ghrepo.Repository) ghrepo.Repository) RepositoryCredential {
	return func(ctx context.Context, role RepositoryLeaseRole, repo ghrepo.Repository) (ghconfig.Bundle, error) {
		tokens, ok := source.(RepositoryTokens)
		if !ok {
			return ghconfig.Bundle{}, fmt.Errorf("%w: the configured GitHub Apps cannot mint repository-only tokens", ErrNarrowingRefused)
		}
		canonical := serving(repo)
		lease, err := tokens.RepositoryToken(ctx, role, canonical)
		if err != nil {
			return ghconfig.Bundle{}, err
		}
		owner := strings.ToLower(canonical.Owner())
		rendered := ghconfig.RenderInstallation(lease.Token, string(role.App), lease.ExpiresAt, lease.Installation)
		bundle := ghconfig.Bundle{Default: owner, Dirs: map[string]ghconfig.Rendered{owner: rendered}}
		if !strings.EqualFold(repo.String(), canonical.String()) {
			bundle.Pairs = []ghrepo.Rename{{From: repo, To: canonical}}
		}
		return bundle, nil
	}
}

type RoleCredential func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error)

func GitHubCredential(source Source, served func(ghrepo.Repository) bool, renames ghrepo.Renames,
	installed *Installed, left *LeftOut, apps RoleApps, log *slog.Logger) RoleCredential {
	return roleCredential(source, mintAs(source, served, renames, installed, left, log, false), apps)
}

// GitHubReadCredential keeps the role's normal installation and rename routing but uses read leases.
func GitHubReadCredential(source Source, served func(ghrepo.Repository) bool, renames ghrepo.Renames, apps RoleApps, log *slog.Logger) RoleCredential {
	return roleCredential(source, mintAs(source, served, renames, nil, nil, log, true), apps)
}

func roleCredential(source Source, mint appMint, apps RoleApps) RoleCredential {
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
	installed *Installed, left *LeftOut, log *slog.Logger, read bool) appMint {
	return func(ctx context.Context, app AppRole, _ string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
		owners := source.InstalledOwners
		if reader, ok := source.(interface {
			readBundleOwners(context.Context, AppRole) ([]string, error)
		}); read && ok {
			owners = reader.readBundleOwners
		}
		layout, err := installedLayout(ctx, owners, app, role, served, renames, installed, repo)
		if err != nil {
			return ghconfig.Bundle{}, err
		}
		return mintBundle(ctx, source, app, role, read || role == claim.RoleRetro, layout.dflt, layout, left, log)
	}
}

func GitHubBundles(source Source, served func(ghrepo.Repository) bool, renames ghrepo.Renames,
	installed *Installed, left *LeftOut, apps RoleApps, log *slog.Logger) func() *Bundles {
	names := leaseRoleNames(source)
	return func() *Bundles {
		walk := &walkInstallations{Source: source, names: names, read: map[AppRole][]string{}}
		bundles := memosOver(mintAs(walk, served, renames, installed, left, log, false), apps)()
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
	readOnly  bool
}

func (b *Bundles) ReadOutsideTask(ctx context.Context, loc runtime.Locator) (*OutsideTaskLease, error) {
	if b.apps.OutsideTask == nil {
		if loc.OutsideTask {
			return nil, errors.New("the outside task has no credential authority reader")
		}
		return nil, nil
	}
	return b.apps.OutsideTask(ctx, loc)
}

func (b *Bundles) OutsideTaskBundle(ctx context.Context, scope OutsideTaskLease) (ghconfig.Bundle, error) {
	app, profile, err := leaseForRole(scope.Role, scope.Planned, b.names)
	if err != nil {
		return ghconfig.Bundle{}, err
	}
	return b.bundle(ctx, "", scope.Role, scope.Repository, app, profile)
}

func (b *Bundles) CheckOutsideTask(ctx context.Context, loc runtime.Locator, scope OutsideTaskLease) error {
	current, err := b.ReadOutsideTask(ctx, loc)
	if err != nil {
		return err
	}
	if current == nil || *current != scope {
		return errors.New("the original task changed while renewing its credential")
	}
	return nil
}

func (b *Bundles) Bundle(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
	app, leaseRole, err := b.apps.lease(ctx, issue, role, b.names)
	if err != nil {
		return ghconfig.Bundle{}, err
	}
	return b.bundle(ctx, issue, role, repo, app, leaseRole)
}

func (b *Bundles) bundle(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository, app AppRole, leaseRole string) (ghconfig.Bundle, error) {
	key := bundleKey{app: app, leaseRole: leaseRole, repo: strings.ToLower(repo.String()), readOnly: role == claim.RoleRetro}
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
		owner := strings.ToLower(defaultOwner)
		owners, err := installedOwnersHolding(ctx, source, appRole, func(owners []string) bool {
			layout, _ := bundleDirs(owners, served, renames, ghrepo.Repository{})
			return owner == "" || layout.owners[owner]
		})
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

func installedOwnersHolding(ctx context.Context, source OwnerInstallations, role AppRole, holds func([]string) bool) ([]string, error) {
	if holding, ok := source.(interface {
		installedOwnersHolding(context.Context, AppRole, func([]string) bool) ([]string, error)
	}); ok {
		return holding.installedOwnersHolding(ctx, role, holds)
	}
	return source.InstalledOwners(ctx, role)
}

func installedLayout(ctx context.Context, ownersOf func(context.Context, AppRole) ([]string, error), appRole AppRole, role claim.Role,
	served func(ghrepo.Repository) bool, renames ghrepo.Renames, installed *Installed, repo ghrepo.Repository) (bundleLayout, error) {
	owners, err := ownersOf(ctx, appRole)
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

func AddressingDirs(served func(ghrepo.Repository) bool, renames ghrepo.Renames, installed *Installed, left *LeftOut, app AppRole, repo ghrepo.Repository) []string {
	return gitHubDirs(served, renames, installed, left, []AppRole{app}, repo, true)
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
			if dir.name == dir.owner {
				bundle.InstallationOwners = append(bundle.InstallationOwners, dir.owner)
			}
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

func LaunchFailure(err error) error {
	var trouble *TransientError
	var failed *commandFailed
	var parked *ParkedRead
	switch {
	case err == nil, errors.As(err, new(*runtime.CredentialRefused)), errors.As(err, new(*runtime.CredentialWaits)):
		return err
	case errors.As(err, &parked):
		return &runtime.CredentialWaits{Err: err, RetryAfter: parked.RetryAfter}
	case errors.As(err, &trouble):
		return &runtime.CredentialWaits{Err: err, RetryAfter: rateLimitWait(err)}
	case errors.Is(err, runtime.ErrNoGitHubOwner) || leaveOutReason(err) != "" || errors.As(err, new(*brokerRefused)):
		return &runtime.CredentialRefused{Err: err}
	case errors.As(err, &failed):
		return &runtime.CredentialWaits{Err: err, RetryAfter: failed.retryAfter}
	}
	return err
}

func rateLimitWait(err error) time.Duration {
	var answered *AnswerError
	if errors.As(err, &answered) && answered.Answer != nil && answered.Answer.RateLimited {
		return answered.Answer.RetryAfter
	}
	return 0
}
