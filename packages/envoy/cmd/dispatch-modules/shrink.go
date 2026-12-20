package main

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

// movesRegistry holds the move maps, from the repository's root (tools/moves/README.md).
const movesRegistry = "tools/moves/registry"

// shrinkOnly is check --base's rule: the crossing list and the kit list only shrink against the
// base, the commit base names. A line of the crossing list passes where the base's list holds a
// line of the same importer, import and rule, whatever its remover, and a kit where the base's list
// names it. A line or a kit that the base lacks passes only where a carried map rewrites it: a move
// map that the head's registry holds and the base's does not, and that names the list among its
// non_go_targets by the list's own path (a directory or a glob there names no list here, so such a
// map exempts nothing). Such maps rewrite a base line to a head line of the same rule and remover
// whose importer, imported package or both they move (movesFile, movesPackage), and a base kit to
// the name that a file_rename pair moves it to. Where the base holds no such list, the list is new
// and refuses nothing. It reads the base and the base's registry with git, and the head's maps from
// the checkout.
func (c *checker) shrinkOnly(set *tables.Set, m *model, base string) {
	if _, err := c.git("rev-parse", "--verify", "--quiet", "--end-of-options", base+"^{commit}"); err != nil {
		c.fail("--base %s names no commit of the checkout: %v", base, err)
		return
	}
	var added []moveMap
	read := false
	// carried gives the maps that the head adds and that name list among their non_go_targets.
	carried := func(list string) []moveMap {
		if !read {
			read = true
			var err error
			if added, err = c.addedMaps(base); err != nil {
				c.fail("read the move maps that the head adds to the base %s: %v", base, err)
			}
		}
		var maps []moveMap
		for _, mm := range added {
			if slices.Contains(mm.NonGoTargets, tables.EnvoyTree+"/"+list) {
				maps = append(maps, mm)
			}
		}
		return maps
	}

	if data, ok := c.baseFile(base, kitsFile); ok {
		baseKits, err := parseKits(kitsFile+" at "+base, data)
		if err != nil {
			c.fail("%v", err)
		}
		for _, kit := range m.Kits {
			if slices.Contains(baseKits, kit) || slices.ContainsFunc(baseKits, func(from string) bool {
				return slices.ContainsFunc(carried(kitsFile), func(mm moveMap) bool {
					return mm.Kind == "file_rename" && mm.renames(tables.EnvoyTree+"/"+from, tables.EnvoyTree+"/"+kit)
				})
			}) {
				continue
			}
			c.fail("%s: the base %s does not name the kit %s, and the list only shrinks: %s allows Dispatch no kit that the base does not name", kitsFile, base, kit, reachesRule)
		}
	}

	if data, ok := c.baseFile(base, crossingList.file); ok {
		baseLines, err := parseList(crossingList.file+" at "+base, data, moduleIDs(set), crossingList)
		if err != nil {
			c.fail("%v", err)
		}
		held := map[refusedPair]bool{}
		for _, line := range baseLines {
			held[refusedPair{line.Importer, line.Imported, line.Rule}] = true
		}
		for _, line := range m.Crossing {
			if held[refusedPair{line.Importer, line.Imported, line.Rule}] || slices.ContainsFunc(baseLines, func(from baselineLine) bool {
				return rewrites(carried(crossingListFile), from, line)
			}) {
				continue
			}
			c.fail("%s: the base %s holds no line %s, and the list only shrinks: %s may let no import stand that the base's list does not", crossingListFile, base, line, line.Rule)
		}
	}
}

// rewrites says whether maps rewrite the crossing line from to the line to: the two have the same
// rule and remover, and to's importer and imported package are each from's or where one of maps
// moves it, one of them at least moved.
func rewrites(maps []moveMap, from, to baselineLine) bool {
	if from.Rule != to.Rule || from.Key != to.Key || from.Importer == to.Importer && from.Imported == to.Imported {
		return false
	}
	file := func(rel string) string { return tables.EnvoyTree + "/" + rel }
	return (from.Importer == to.Importer || slices.ContainsFunc(maps, func(mm moveMap) bool {
		return mm.movesFile(file(from.Importer), file(to.Importer))
	})) && (from.Imported == to.Imported || slices.ContainsFunc(maps, func(mm moveMap) bool {
		return mm.movesPackage(file(from.Imported), file(to.Imported))
	}))
}

// baseFile gives the bytes of name, a file under packages/envoy, at the commit base, and false where
// the base holds no such file. It fails where git cannot read the base.
func (c *checker) baseFile(base, name string) ([]byte, bool) {
	file := tables.EnvoyTree + "/" + name
	listed, err := c.git("ls-tree", "--name-only", "--end-of-options", base, "--", file)
	if err != nil {
		c.fail("read %s at the base %s: %v", file, base, err)
		return nil, false
	}
	if strings.TrimSpace(string(listed)) != file {
		return nil, false
	}
	data, err := c.git("show", "--end-of-options", base+":"+file)
	if err != nil {
		c.fail("read %s at the base %s: %v", file, base, err)
		return nil, false
	}
	return data, true
}

// moveMap is what shrinkOnly reads of a move map (tools/moves/README.md): its kind, the sources and
// destinations that it pairs by index, and the other files whose text it rewrites.
type moveMap struct {
	Kind         string   `json:"kind"`
	Sources      []string `json:"sources"`
	Destinations []string `json:"destinations"`
	NonGoTargets []string `json:"non_go_targets"`
}

// movesFile says whether the map moves what the Go file from holds to the file to, both repository
// paths: a file_rename pair from its source, the file or a directory above it, to the same path
// under its destination; a go_decl_extract's declarations from a non-test file of its source
// package to its first destination, or a test file that one of its further pairs moves whole; or a
// file_split's one source file to an entry file under one of its destination directories.
func (mm moveMap) movesFile(from, to string) bool {
	switch mm.Kind {
	case "file_rename":
		return mm.renames(from, to)
	case "go_decl_extract":
		for i := 0; i < len(mm.Sources) && i < len(mm.Destinations); i++ {
			if i == 0 && path.Dir(from) == mm.Sources[0] && tables.IsNonTestGo(path.Base(from)) && to == mm.Destinations[0] ||
				i > 0 && from == mm.Sources[i] && to == mm.Destinations[i] {
				return true
			}
		}
	case "file_split":
		return len(mm.Sources) == 1 && from == mm.Sources[0] && slices.ContainsFunc(mm.Destinations, func(dir string) bool {
			return strings.HasPrefix(to, dir+"/")
		})
	}
	return false
}

// movesPackage says whether the map moves the package directory from to to, both repository paths:
// a file_rename pair from its source, the directory or one above it, to the same path under its
// destination, or a go_decl_extract's declarations from its source package to the package of its
// first destination.
func (mm moveMap) movesPackage(from, to string) bool {
	switch mm.Kind {
	case "file_rename":
		return mm.renames(from, to)
	case "go_decl_extract":
		return len(mm.Sources) > 0 && len(mm.Destinations) > 0 && from == mm.Sources[0] && to == path.Dir(mm.Destinations[0])
	}
	return false
}

// renames says whether a pair of the map moves from, its source or a path under it, to the same
// path under the pair's destination.
func (mm moveMap) renames(from, to string) bool {
	for i := 0; i < len(mm.Sources) && i < len(mm.Destinations); i++ {
		rest, ok := strings.CutPrefix(from, mm.Sources[i])
		if ok && (rest == "" || strings.HasPrefix(rest, "/")) && to == mm.Destinations[i]+rest {
			return true
		}
	}
	return false
}

// addedMaps gives each move map that the head's registry holds and the base's does not.
func (c *checker) addedMaps(base string) ([]moveMap, error) {
	manifests, err := fs.Glob(c.fsys, movesRegistry+"/*/manifest.json")
	if err != nil {
		return nil, err
	}
	listed, err := c.git("ls-tree", "-r", "--name-only", "--end-of-options", base, "--", movesRegistry)
	if err != nil {
		return nil, err
	}
	atBase := strings.Fields(string(listed))
	var maps []moveMap
	for _, manifest := range manifests {
		if slices.Contains(atBase, manifest) {
			continue
		}
		data, err := fs.ReadFile(c.fsys, manifest)
		if err != nil {
			return nil, err
		}
		var mm moveMap
		if err := json.Unmarshal(data, &mm); err != nil {
			return nil, fmt.Errorf("%s: %w", manifest, err)
		}
		maps = append(maps, mm)
	}
	return maps, nil
}

// git runs git with args in the repository's root and returns its standard output, or an error
// that holds its standard error.
func (c *checker) git(args ...string) ([]byte, error) {
	stdout, stderr, exit, err := command(c.repo.root, nil, "git", args...)
	if err != nil {
		return nil, err
	}
	if exit != 0 {
		return nil, fmt.Errorf("git %s exited %d: %s", strings.Join(args, " "), exit, strings.TrimSpace(string(stderr)))
	}
	return stdout, nil
}
