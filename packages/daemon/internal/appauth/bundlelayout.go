package appauth

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

type bundleDir struct {
	name  string
	owner string
}

type bundleLayout struct {
	dirs    []bundleDir
	owners  map[string]bool
	pairs   []ghrepo.Rename
	dflt    string
	refused []string
}

func (l bundleLayout) lease(name string, read bool) dirLease {
	if at := slices.IndexFunc(l.dirs, func(dir bundleDir) bool { return dir.name == name }); at >= 0 {
		return dirLease{read: read, owner: l.dirs[at].owner}
	}
	return dirLease{read: read, owner: name}
}

func bundleDirs(installed []string, served func(ghrepo.Repository) bool, renames ghrepo.Renames, repo ghrepo.Repository) (bundleLayout, error) {
	aliases := renames.OwnerAliases(served)
	dflt, moving := Route(served, renames, repo)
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
		layout.dflt = dflt
		candidates[layout.dflt] = true
	}
	for _, name := range slices.Sorted(maps.Keys(candidates)) {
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

func Route(served func(ghrepo.Repository) bool, renames ghrepo.Renames, repo ghrepo.Repository) (dir string, pairs []ghrepo.Rename) {
	pairs = renames.Moving(served)
	if !repo.IsZero() {
		dir, _, _ = ghconfig.RouteDir(pairs, repo.Owner(), repo.Name())
	}
	return dir, pairs
}

func noDirectoryName(name string) error {
	return fmt.Errorf("the gh bundle directory %q is no lowercased GitHub login", name)
}
