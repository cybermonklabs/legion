package appauth

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

// bundleDir is a directory and the owner whose installation mints its token.
type bundleDir struct {
	name  string
	owner string
}

// bundleLayout describes the directories, their owner accounts, routing pairs and default.
type bundleLayout struct {
	dirs    []bundleDir
	owners  map[string]bool
	pairs   []ghrepo.Rename
	dflt    string
	refused []string
}

// lease returns the mint for a directory.
func (l bundleLayout) lease(name string, read bool) dirLease {
	if at := slices.IndexFunc(l.dirs, func(dir bundleDir) bool { return dir.name == name }); at >= 0 {
		return dirLease{read: read, owner: l.dirs[at].owner}
	}
	return dirLease{read: read, owner: name}
}

// bundleDirs describes a bundle for every account the App is installed on, together with
// resolved rename aliases and the directory its issue's repository routes to.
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
func bundleDirs(installed []string, served func(ghrepo.Repository) bool, renames ghrepo.Renames, repo ghrepo.Repository) (bundleLayout, error) {
	// The rename rule is read per repository: a pair resolves exactly when its `to` is served and
	// its `from` is not, which is asked of the two repositories themselves.
	aliases := renames.OwnerAliases(served)
	moving := renames.Moving(served)
	owners := make(map[string]bool, len(installed))
	for _, owner := range installed {
		owners[strings.ToLower(owner)] = true
	}
	candidates := maps.Clone(owners)
	for from := range aliases {
		candidates[from] = true
	}
	layout := bundleLayout{owners: candidates, pairs: moving}
	if !repo.IsZero() {
		layout.dflt, _, _ = ghconfig.RouteDir(moving, repo.Owner(), repo.Name())
		candidates[layout.dflt] = true
	}
	for _, name := range slices.Sorted(maps.Keys(candidates)) {
		// An alias uses the moved-to owner's lease only if the App has no installation on
		// the alias owner itself.
		mint := name
		if alias := aliases[name]; alias != "" && !owners[name] {
			mint = alias
		}
		if !ghconfig.IsOwner(name) {
			if name == layout.dflt {
				return bundleLayout{}, noDirectoryName(name)
			}
			layout.refused = append(layout.refused, name)
			continue
		}
		layout.dirs = append(layout.dirs, bundleDir{name: name, owner: mint})
	}
	return layout, nil
}

// noDirectoryName is the refusal of an owner whose name is no directory's (ghconfig.IsOwner):
// the failure of a bundle whose default it is, and what is said of every other such owner,
// which is left out (bundleDirs, mintBundle).
func noDirectoryName(name string) error {
	return fmt.Errorf("the gh bundle directory %q is no lowercased GitHub login", name)
}
