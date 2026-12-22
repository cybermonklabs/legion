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

// ErrDefaultOwnerNotInstalled is ControllerCredential's refusal of a controller asked for a
// default owner that the review App is installed on none of, and that no configured rename moved
// a repository away from (bundleDirs). The API answers it as DEFAULT_OWNER_NOT_INSTALLED
// (internal/api's controllerGitHubCredential).
var ErrDefaultOwnerNotInstalled = errors.New("is no owner the controller's App is installed on")

// RoleCredential is a role's gh bundle for repo on issue, the claim's issue key, minted as the App
// the role acts as there (RoleApps.Of). GitHubCredential is its one-call form, which tests use;
// the daemon's runtimes reach a bundle only through a walk's memo (Bundles.Bundle), which
// GitHubBundles builds over mintAs, the mint GitHubCredential wraps, and a test's stub through
// BundlesOf or BundlesOver.
type RoleCredential func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error)

// GitHubCredential builds a role's gh bundle from the installations of the App it acts as.
// Each owner's token reaches that installation's repositories at the role's permissions.
// The issue's repository selects the default directory and configured renames route moved
// repositories. A definitive mint refusal leaves a non-default owner's directory out.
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

// appMint builds a role's bundle as the App selected for its issue.
type appMint func(ctx context.Context, app AppRole, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error)

// mintAs reads the App's installations and builds the role's bundle.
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

// GitHubBundles returns a walk-local memo of role bundles.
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

// walkInstallations is one walk's source (GitHubBundles): source itself, with the owners an App
// whose leases tell their role (names) is installed on read once for the walk. Such an App's roles
// each have a bundle of their own, and each build opens with that read (installedLayout), which in
// token mode is a run of the App's token_command releasing every installation; so the walk asks it
// once per App. A read that fails is not kept, so the walk's next bundle of that App reads again,
// as a failed build is not kept either. A walk is one goroutine, so it needs no lock.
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

// BundlesOf is the source of memos over credential for a deployment that defines no role of its
// own and an issue whose plan defines none, each keying a role by the App AppRoleFor gives it
// among Legion's roles: a test's source over a stub of its own. The memo refuses any other role
// (ErrRoleNotDefined) before credential is asked, so a stub that answers a role of the
// deployment's or of a plan's is refused rather than keyed by an App its stub may not mint it as.
func BundlesOf(credential RoleCredential) func() *Bundles { return BundlesOver(credential, RoleApps{}) }

// BundlesOver makes walk-local memos over credential.
func BundlesOver(credential RoleCredential, apps RoleApps) func() *Bundles {
	return memosOver(func(ctx context.Context, _ AppRole, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
		return credential(ctx, issue, role, repo)
	}, apps)
}

// memosOver memoizes the mint by its App, role and repository.
func memosOver(mint appMint, apps RoleApps) func() *Bundles {
	return func() *Bundles {
		return &Bundles{mint: mint, apps: apps, built: map[bundleKey]ghconfig.Bundle{}}
	}
}

// Bundles holds the role credentials built during one runtime walk.
type Bundles struct {
	mint appMint
	apps RoleApps
	// names says which Apps' leases tell their role (leaseRoleNames); nil tells none.
	names func(AppRole) bool
	built map[bundleKey]ghconfig.Bundle
}

// bundleKey identifies a bundle in a walk.
type bundleKey struct {
	app       AppRole
	leaseRole string
	repo      string
}

// Bundle builds or reuses the credential for a role and its issue's repository.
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

// ControllerCredential builds the controller's read-only bundle for every installed owner.
func ControllerCredential(source Source, served func(ghrepo.Repository) bool, renames ghrepo.Renames,
	installed *Installed, left *LeftOut, log *slog.Logger) runtime.ControllerCredential {
	return func(ctx context.Context, defaultOwner string) (ghconfig.Bundle, error) {
		appRole, err := AppRoleFor(claim.RoleController, nil, Planned{})
		if err != nil {
			return ghconfig.Bundle{}, err
		}
		owners, err := source.InstalledOwners(ctx, appRole)
		if err != nil {
			return ghconfig.Bundle{}, fmt.Errorf("read the owners the %s App is installed on for %s: %w", appRole, claim.RoleController, err)
		}
		// A bundle asked for with no default, as a launch's and an empty-default controller's
		// refresh ask, records the owners it read only once its mint succeeds, or where there is
		// no owner to mint: a refused mint would record an owner no replacement pod could be
		// handed, and the drift read would replace the pod for it at every launch. A named default
		// records the read before its mint, as every role bundle does (installedLayout).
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

// installedLayout reads the App's installed owners and describes their bundle.
func installedLayout(ctx context.Context, installations OwnerInstallations, appRole AppRole, role claim.Role,
	served func(ghrepo.Repository) bool, renames ghrepo.Renames, installed *Installed, repo ghrepo.Repository) (bundleLayout, error) {
	owners, err := installations.InstalledOwners(ctx, appRole)
	if err != nil {
		return bundleLayout{}, fmt.Errorf("read the owners the %s App is installed on for %s: %w", appRole, role, err)
	}
	installed.record(appRole, owners)
	return bundleDirs(owners, served, renames, repo)
}

// LeftOut is the daemon's record of the gh bundle directories a mint could not fill, its lease
// refused or failed (mintBundle): one record per project, made by internal/daemon beside the
// Installed record and handed to GitHubCredential, ControllerCredential and GitHubDirs alike, so
// the set a pod's gh projection is compared against is the set a mint really produces.
//
// Without it an owner whose lease cannot be minted costs the pod more than that owner:
// no bundle holds the directory, so no pod projects it, while the comparison names it at every
// sweep (sandbox's movedGhDirs), an update round asks every worker in the pod to do the steps of
// its update message (supervise.UpdateTask), the pod is replaced, and its new bundle lacks the
// directory again — for ever (INFRA-513).
//
// It is sticky, not timed: a directory stays recorded left out until a mint of it answers, which
// clears it, and the comparison then names it once and the pod is replaced once, which is right.
// It is kept per App role, and read for the App roles of the pod an answer is about alone
// (left, GitHubDirs): the set every role of a pod is read against is the one all of its roles'
// Apps' bundles hold, though each role projects its own (sandbox's gitHubBundles), so a directory
// one of its own Apps does not reach is never asked of such a pod, however readily the other App
// mints it — while what the other App's mint found says nothing about a pod that does not run
// it. The project controller's pod runs the review App alone: were the implement App's record
// read for it too, a controller launched before an
// owner was served would never be found to lack that owner's directory, its gh would hold no
// token for an owner the review App reaches, and in a project with no live issue pod nothing
// would mint for the implement App to clear the record (INFRA-513).
//
// A nil record holds nothing and names nothing left out: the API's controller route builds a
// bundle of its own per request (internal/api's controllerGitHubCredential), and no pod's
// projection is ever compared against that one.
type LeftOut struct {
	mu   sync.Mutex
	dirs map[AppRole]map[string]bool
}

// NewLeftOut is a record of nothing: every directory is served until a mint of it fails.
func NewLeftOut() *LeftOut { return &LeftOut{dirs: map[AppRole]map[string]bool{}} }

// record holds what role's mint of the directory dir found: left, that the directory's lease
// could not be minted, or, false, that the mint answered for it, which clears what an earlier
// mint recorded.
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

// left reports that the last mint of dir as one of roles — the App roles of the pod the answer
// is for — left it out of that role's bundle, so no pod of those Apps created now projects it
// (GitHubDirs). A pod running one of them is told nothing by what the mints of an App it does
// not run found.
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

// Installed is the daemon's record of the owner accounts each App was last read installed on
// (OwnerInstallations), kept as two reads apart: the read of that App's last bundle build
// (record), and the read the boot's proof of that App's key made (RecordProof). One record per
// project, made by internal/daemon beside the LeftOut record and handed to the same three, so
// the drift check has an owner set to compare a pod against without asking GitHub for one, and
// a launch's addressing has its App's owners from the first launch on.
//
// It is what it says and no more: the installations as the last bundle build of that App read
// them, which may be a minute old and may have been read for another role of the same App. A
// controller bundle asked for without a default records its read only after a successful mint,
// or when the read establishes that there is no owner to mint for.
// That is what an honest comparison a pod is replaced on may use, while every bundle makes its
// own read (InstalledOwners): a pod is a thing of the last launch, so comparing it against the
// last read is the question the drift check asks, and the bundle a replacement pod is handed is
// built on the read made for it. The boot's read is no such comparison: no mint has run at boot,
// so nothing says which of its owners a bundle leaves out (LeftOut, which only a bundle's mint
// fills), and a set built from it would name an owner whose mint GitHub refuses and read every
// pod as lacking that owner's directory. So the drift check reads the bundles' reads alone: a
// role whose App no bundle has built for yet is recorded nothing there, and GitHubDirs then
// names no directory at all and leaves every pod where it is, as it does for a bundle it cannot
// describe. The boot's read stands in for a bundle's only where a launch's addressing asks
// (Owners, AddressingDirs) and no bundle of the App has been built yet.
//
// A nil record records nothing and answers for nothing, as a nil LeftOut does: the API's
// controller route builds a bundle of its own per request (internal/api's
// controllerGitHubCredential), and no pod's projection is ever compared against that one.
type Installed struct {
	mu sync.Mutex
	// owners holds, per App role, the owner accounts that App's last bundle build read,
	// lowercased and sorted (record).
	owners map[AppRole][]string
	// proved holds, per App role, the owner accounts the boot's proof of that App's key read, in
	// the same form (RecordProof).
	proved map[AppRole][]string
}

// NewInstalled is a record of nothing: no App has been read yet, so no pod is compared against
// anything until the first bundle of its Apps is built, whatever the boot's proof records in it.
func NewInstalled() *Installed {
	return &Installed{owners: map[AppRole][]string{}, proved: map[AppRole][]string{}}
}

// record holds the owners role's App was read installed on by a bundle's build
// (installedLayout or ControllerCredential), replacing an earlier read. It is the one read
// a pod is compared against (GitHubDirs); the boot's read is RecordProof's.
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

// RecordProof holds the owners role's App was read installed on by the boot's proof of its key
// (internal/daemon's proveAppKeys), which reads the same installations a bundle does, so a
// launch's addressing has its App's owners from the first launch on (Owners, AddressingDirs). It
// is kept apart from a bundle's read and is never what a pod is compared against (GitHubDirs):
// no mint has run yet, so nothing says which of those owners a bundle leaves out.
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

// Owners is the owner accounts role's App was installed on when its last bundle was built, or,
// while no bundle of it has been built, when the boot proved its key (RecordProof), and whether
// either has read it at all: what internal/daemon tells a launch its own App reaches
// (daemon.RepositoriesClause), which may be a minute old and may have been read for another role
// of the same App, as this record's own doc says. It is no set to mint from — a bundle makes its
// own read at every build (GitHubCredential, InstalledOwners) — and the answer is the record's
// own slice copied, so a caller that sorts or appends to it moves nothing here.
func (i *Installed) Owners(role AppRole) ([]string, bool) {
	if i == nil {
		return nil, false
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	owners, read := i.lastRead(role, true)
	return slices.Clone(owners), read
}

// lastRead is the owners role's App was last read installed on, and whether it has been read: by
// its last bundle build, or, where proofs and no bundle of it has been built yet, by the boot's
// proof of its key. The caller holds mu.
func (i *Installed) lastRead(role AppRole, proofs bool) ([]string, bool) {
	if owners, built := i.owners[role]; built || !proofs {
		return owners, built
	}
	owners, proved := i.proved[role]
	return owners, proved
}

// shared is the owners every one of roles' Apps was last read installed on — their
// intersection — and whether every one of them has been read at all, by a bundle build or,
// where proofs, by the boot's proof of its key (lastRead). The set every role of a pod is read
// against is the one all of its roles' Apps hold, though each role projects its own bundle
// (sandbox's gitHubBundles), so an owner one of its Apps is not installed on is never asked of
// such a pod however readily the other App mints it. A role nothing has been read for leaves the
// answer unknown: a set built without it would name a pod lacking for a directory an App that has
// never been read may well not hold.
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

// GitHubDirs answers the directories shared by the Apps' last installed-owner readings,
// excluding directories their mints could not fill. The runtime uses it to detect drift.
func GitHubDirs(served func(ghrepo.Repository) bool, renames ghrepo.Renames, installed *Installed, left *LeftOut, roles []AppRole, repo ghrepo.Repository) []string {
	return gitHubDirs(served, renames, installed, left, roles, repo, false)
}

// AddressingDirs also uses the boot's installation proof before the first bundle is built.
func AddressingDirs(served func(ghrepo.Repository) bool, renames ghrepo.Renames, installed *Installed, left *LeftOut, roles []AppRole, repo ghrepo.Repository) []string {
	return gitHubDirs(served, renames, installed, left, roles, repo, true)
}

// gitHubDirs is GitHubDirs and AddressingDirs, which differ only in proofs: whether the boot's
// proof of an App's key stands in for a bundle of it not built yet (Installed.shared).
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

// dirLease names the owner and permission set of a directory's installation-wide token.
type dirLease struct {
	read  bool
	owner string
}

// scope is the lease cache key for a directory.
func (d dirLease) scope(role AppRole) scope { return leaseScope(d.read, role, d.owner) }

// mint asks tokens for the lease, as the App role.
func (d dirLease) mint(ctx context.Context, tokens Tokens, role AppRole) (Lease, error) {
	if d.read {
		return tokens.ReadToken(ctx, role, d.owner)
	}
	return tokens.Token(ctx, role, d.owner)
}

// mintBundle renders the installation-wide leases described by layout. A definitive refusal
// leaves a non-default directory out; a default refusal or transient failure fails the bundle.
func mintBundle(ctx context.Context, tokens Tokens, appRole AppRole, role claim.Role, read bool, dflt string, layout bundleLayout, left *LeftOut, log *slog.Logger) (ghconfig.Bundle, error) {
	if len(layout.owners) == 0 {
		return ghconfig.Bundle{}, fmt.Errorf("the %s App for %s: %w", appRole, role, runtime.ErrNoGitHubOwner)
	}
	// The pairs are the layout's, whatever the mints answer: a pair whose `to` owner is left out
	// of the bundle stays in the file and is refused where a request routes to that missing
	// directory, which is the one answer that cannot send a request the wrong owner's token
	// (ghconfig.Bundle.Pairs).
	bundle := ghconfig.Bundle{Dirs: make(map[string]ghconfig.Rendered, len(layout.dirs)), Pairs: layout.pairs}
	how := ""
	if read {
		how = "read-only "
	}
	// own is the lease the default directory holds, which every directory sharing it holds too:
	// a configured rename's alias directory shares the lease of the owner the repository moved
	// to, so the scope is what says whether a failure is the default's, never the name.
	own := layout.lease(dflt, read).scope(appRole)
	minted := make(map[scope]ghconfig.Rendered, len(layout.dirs))
	failed := map[scope]error{}
	// failures is why each owner left out was, naming it, for a bundle every one of whose
	// owners was left out (bundleDefault): the names that are no directory's first, then each
	// left-out scope's error in the layout's order.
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

// bundleDefault is the directory the bundle's GH_CONFIG_DIR names: dflt, the directory the caller
// asked for, which mintBundle has already failed the bundle for where its lease could not be
// minted, or, where it asked for none, the first directory the mint answered for, sorted
// (layout.dirs comes sorted by name).
//
// A caller that named none and whose every owner failed has no directory to be served from, and
// is refused with every owner's failure (failures): a bundle without a default would be refused
// later as one whose default holds no gh files (ghconfig.Bundle.Validate), long after the asks
// that could say why. Where every one of those was GitHub refusing the lease, the refusal is
// ErrNarrowingRefused, as each of them is.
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

// dirEntry is the directory's lease, rendered as gh's two files: a mint that fails is the whole
// directory, which mintBundle leaves out or fails the bundle for.
func dirEntry(ctx context.Context, tokens Tokens, appRole AppRole, hold dirLease) (ghconfig.Rendered, error) {
	lease, err := hold.mint(ctx, tokens, appRole)
	if err != nil {
		return ghconfig.Rendered{}, err
	}
	return ghconfig.Render(lease.Token, string(appRole), lease.ExpiresAt), nil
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
