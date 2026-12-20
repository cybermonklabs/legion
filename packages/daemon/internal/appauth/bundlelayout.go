package appauth

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

// bundleDir is one directory of a gh bundle: name, its path under the bundle's root; owner, the
// account whose installation mints the lease it holds; and repositories, the names of that
// account's repositories the lease reaches, as repositoryNames writes them. Name and owner are the
// same name but for a configured rename's alias directory, which holds the lease of the owner that
// serves the repository the pair moved (bundleDirs).
type bundleDir struct {
	name         string
	owner        string
	repositories []string
}

// bundleLayout is a gh bundle as bundleDirs describes it: dirs, every directory it holds with
// the owner each one's lease is minted on and the repositories it names; owners, every owner name
// the bundle answers for as a set, which a controller's asked-for owner is read against; pairs,
// the configured renames the bundle routes a request by (ghconfig.Bundle.Pairs); dflt, the
// directory the issue's own repository routes to by those pairs, which is the bundle's default,
// or "" for a call naming no repository; refused, the names among owners that are no
// directory's (ghconfig.IsOwner), sorted, which dirs leaves out; and known, every owner the
// bundle could hold a directory for — each installed owner, each owner a configured rename moved a
// repository away from and the default — whether or not a repository it names is of that owner,
// which the controller's asked-for owner is read against (ControllerCredential); and issue, the
// lease of the issue's own repository alone on the owner whose installation holds it now, the
// default directory's fallback where its lease of the claim's repositories is refused
// (mintBundle), and the zero dirLease for a call naming no repository.
type bundleLayout struct {
	dirs    []bundleDir
	owners  map[string]bool
	pairs   []ghrepo.Rename
	dflt    string
	refused []string
	known   map[string]bool
	issue   dirLease
}

// lease is the ask that mints the lease of the directory name, read or the App's own: the
// directory's owner and repositories (bundleDirs), and name alone, naming no repository, for a
// name the layout holds no directory for.
func (l bundleLayout) lease(name string, read bool) dirLease {
	if at := slices.IndexFunc(l.dirs, func(dir bundleDir) bool { return dir.name == name }); at >= 0 {
		return dirLease{read: read, owner: l.dirs[at].owner, repositories: l.dirs[at].repositories}
	}
	return dirLease{read: read, owner: name}
}

// bundleDirs is the one description of a gh bundle's directories: every directory it holds,
// sorted by name, with the owner whose installation mints the lease each one carries and the
// repositories of that owner the lease names. GitHubCredential mints the role's own lease of
// those from it, ControllerCredential the reading lease, and GitHubDirs names it, so no two of the
// three can hold a directory the others do not.
//
// It takes three inputs. installed is the owner accounts the role's App is installed on, which
// bounds the directories: a lease is minted on one account's installation. The repositories its
// leases name are repo, where the call names one, and named, each turned into the name GitHub
// holds it under now (ghrepo.Renames.Serving), as the directory routing turns repo; a directory
// whose owner holds none of them is no directory of the bundle, since a lease naming no repository
// would reach every repository the installation holds, and narrowing never widens. served is
// whether both role Apps answered installed on a repository, as the daemon's repository state
// holds GitHub's answers (internal/daemon's repositories.servesRepository), which the rename rule
// reads and nothing else does: a pair resolves on whether each of its two repositories is served,
// never on which owners an App is installed on, which is the production failure the paragraph
// below records.
//
// The directories are one per installed owner, every owner a configured rename moved a
// repository away from (ghrepo.Renames.OwnerAliases) beside them, and the directory repo routes
// to by the layout's own pairs (ghconfig.RouteDir), which is the role's and not the project's:
// repo's recorded owner, or, for the repository a resolving pair moved, the owner it moved to,
// the recorded owner being in the set already as that pair's alias, each kept where its lease
// names a repository. The last one is the bundle's default and the directory the pod's
// GH_CONFIG_DIR names (GitHubCredential), routed by the rule `legion gh` and `legion
// git-credential` route a request by, so GH_CONFIG_DIR holds the lease the issue's own repository
// is answered from, and it names that repository always. It is in the set whatever the
// installations say so that an owner no installation of the App answers for is GitHub's own
// refusal of that mint, said where the ask was made, rather than a bundle quietly missing the
// directory it is served from.
//
// A rename's alias owner is no owner of its own where the App is installed on no such account:
// its directory's lease is minted for the owner the repository moved to, whose installation
// holds it now, which makes the pair's two directories one entry — the deployment's own case,
// where the bundle holds sjawhar for sjawhar/legion, which GitHub serves as
// cybermonklabs/legion. Where the App is installed on that account, the owner is one in its own
// right and its directory holds its own lease of the claim's repositories of that account, where
// it has any, since the pair moved one repository and not the account, while the repository the
// pair moved is reached through the directory of the owner whose installation holds it now — the
// name every GitHub call the daemon makes for such a tree already uses (internal/daemon's
// repositories.serving).
//
// The rename rule is asked one question of each repository — is it served (served) — and never
// whether any repository of a pair's owners is.
// An owner test is the wrong question and was the production failure this rule replaces: a
// project that serves one more repository of the owner a pair moved a repository away from
// serves no more of the moved repository, yet an owner test reads that as the old owner being
// the project's own, stops resolving the pair, and mints every token of it on the installation
// the repository has left. Asked per repository, a pair resolves or does not on its own two
// names, so this is a pure function of its inputs and may be built per call.
//
// The pairs the layout carries are the configured renames that resolve and move a repository to
// another owner's installation (ghrepo.Renames.Moving), which is the same walk the alias map is
// keyed from. They go into the bundle, and from there into its root's pairs file
// (ghconfig.Bundle.Pairs, ghconfig.PairsFile), because a directory per owner cannot answer for
// both repositories of a pair whose two owners the App is installed on: `legion gh` and `legion
// git-credential` route the pair's `from` repository to the `to` owner's directory and every
// other repository of that owner to its own, which is a question about the repository and not
// about the owner (ghroute.DirFor).
//
// A name ghconfig holds to be no owner's directory (ghconfig.IsOwner) is left out of the layout
// and kept in refused, for the bundle to say once it stands (mintBundle), as an owner whose
// mint GitHub answers definitively is. ghconfig's grammar is ghrepo's owner grammar lowercased,
// a managed user's underscore included, so every owner a parsed repository or a configured
// rename names is a directory; what refused is for is a name that is still no directory of a
// bundle — one past GitHub's 39 characters, or a path — which discovery would hand on, since it
// takes any login GitHub lists, and which would otherwise fail the bundle and cost every role of
// the App every other owner. No directory is written from such a name, and no lease is minted
// for it. The one name that cannot be left out is the default's: a bundle with no directory for
// its issue's own repository is no bundle to launch a role on, so that name is an error, as a
// controller's asked-for owner is (ControllerCredential).
func bundleDirs(installed []string, served func(ghrepo.Repository) bool, renames ghrepo.Renames, repo ghrepo.Repository, named []ghrepo.Repository) (bundleLayout, error) {
	// The rename rule is read per repository: a pair resolves exactly when its `to` is served and
	// its `from` is not, which is asked of the two repositories themselves.
	aliases := renames.OwnerAliases(served)
	dflt, moving := Route(served, renames, repo)
	reached := map[string][]string{}
	if !repo.IsZero() {
		named = append([]ghrepo.Repository{repo}, named...)
	}
	for _, one := range named {
		serving := renames.Serving(one, served)
		owner := strings.ToLower(serving.Owner())
		reached[owner] = append(reached[owner], serving.Name())
	}
	for owner, names := range reached {
		reached[owner] = repositoryNames(names)
	}
	owners := make(map[string]bool, len(installed))
	for _, owner := range installed {
		owners[strings.ToLower(owner)] = true
	}
	candidates := maps.Clone(owners)
	for from := range aliases {
		candidates[from] = true
	}
	layout := bundleLayout{owners: map[string]bool{}, pairs: moving, known: candidates}
	if !repo.IsZero() {
		layout.dflt = dflt
		candidates[layout.dflt] = true
		serving := renames.Serving(repo, served)
		layout.issue = dirLease{owner: strings.ToLower(serving.Owner()), repositories: repositoryNames([]string{serving.Name()})}
	}
	for _, name := range slices.Sorted(maps.Keys(candidates)) {
		// A directory holds the lease of the owner its own name means, which is what a `gh`
		// command or a git remote spelling that name asks for. The one name that means another
		// account is an owner a resolving pair moved a repository away from, where no lease of
		// its own could serve the claim — the App is installed on none of it, or the claim works
		// no repository of it but the one the pair moved: that name then means the repository
		// the pair moved, GitHub redirects that to the owner it moved to, and the directory
		// therefore holds that owner's lease, which makes the pair's two directories one entry.
		mint := name
		if alias := aliases[name]; alias != "" && (!owners[name] || len(reached[name]) == 0) {
			mint = alias
		}
		if len(reached[mint]) == 0 {
			if name == layout.dflt {
				return bundleLayout{}, fmt.Errorf("the gh bundle's default directory %q names no repository of %s", name, mint)
			}
			continue
		}
		layout.owners[name] = true
		if !ghconfig.IsOwner(name) {
			if name == layout.dflt {
				return bundleLayout{}, noDirectoryName(name)
			}
			layout.refused = append(layout.refused, name)
			continue
		}
		layout.dirs = append(layout.dirs, bundleDir{name: name, owner: mint, repositories: reached[mint]})
	}
	return layout, nil
}

// Route is the rename rule a gh bundle routes by, as bundleDirs reads it: pairs are the configured
// renames that resolve and move a repository to another owner's installation
// (ghrepo.Renames.Moving over served), which the bundle's pairs file carries, and dir is the
// directory repo routes to over them (ghconfig.RouteDir), its GH_CONFIG_DIR's, "" for a zero repo.
// A role whose GitHub is behind the broker's proxy writes its forwarder's bundle by the same rule
// (internal/runtime/sandbox's forwarder flags), so the two bundles route one repository alike.
func Route(served func(ghrepo.Repository) bool, renames ghrepo.Renames, repo ghrepo.Repository) (dir string, pairs []ghrepo.Rename) {
	pairs = renames.Moving(served)
	if !repo.IsZero() {
		dir, _, _ = ghconfig.RouteDir(pairs, repo.Owner(), repo.Name())
	}
	return dir, pairs
}

// noDirectoryName is the refusal of an owner whose name is no directory's (ghconfig.IsOwner):
// the failure of a bundle whose default it is, and what is said of every other such owner,
// which is left out (bundleDirs, mintBundle).
func noDirectoryName(name string) error {
	return fmt.Errorf("the gh bundle directory %q is no lowercased GitHub login", name)
}
