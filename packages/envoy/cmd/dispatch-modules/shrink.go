package main

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
	"sync"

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
// the name that a file_rename pair moves it to (movesKit). Where the base holds no such list, the
// list is new and refuses nothing. It reads the base and the base's registry with git, and the
// head's maps from the checkout, failing on one that readMoveMap refuses.
func (c *checker) shrinkOnly(set *tables.Set, m *model, base string) {
	if _, err := c.git("rev-parse", "--verify", "--quiet", "--end-of-options", base+"^{commit}"); err != nil {
		c.fail("--base %s names no commit of the checkout: %v", base, err)
		return
	}
	// The head's maps are read only where a line or a kit that the base lacks needs one.
	added := sync.OnceValue(func() []moveMap {
		maps, err := c.addedMaps(base)
		if err != nil {
			c.fail("read the move maps that the head adds to the base %s: %v", base, err)
		}
		return maps
	})
	// carried gives the maps that the head adds and that name list among their non_go_targets.
	carried := func(list string) func() []moveMap {
		return sync.OnceValue(func() []moveMap {
			return slices.DeleteFunc(slices.Clone(added()), func(mm moveMap) bool { return !mm.names(list) })
		})
	}

	if data, ok := c.baseFile(base, kitsFile); ok {
		baseKits, err := parseKits(kitsFile+" at "+base, data)
		if err != nil {
			c.fail("%v", err)
		}
		maps := carried(kitsFile)
		for _, kit := range m.Kits {
			if slices.Contains(baseKits, kit) || slices.ContainsFunc(baseKits, func(from string) bool {
				return slices.ContainsFunc(maps(), func(mm moveMap) bool { return mm.movesKit(from, kit) })
			}) {
				continue
			}
			c.fail("%s: the base %s does not name the kit %s, and the list only shrinks: %s allows Dispatch no kit that the base does not name", kitsFile, base, kit, reachesRule)
		}
	}

	if data, ok := c.baseFile(base, crossingListFile); ok {
		baseLines, err := parseList(crossingListFile+" at "+base, data, moduleIDs(set), crossingList)
		if err != nil {
			c.fail("%v", err)
		}
		held := map[refusedPair]bool{}
		for _, line := range baseLines {
			held[refusedPair{line.Importer, line.Imported, line.Rule}] = true
		}
		maps := carried(crossingListFile)
		for _, line := range m.Crossing {
			if held[refusedPair{line.Importer, line.Imported, line.Rule}] || slices.ContainsFunc(baseLines, func(from baselineLine) bool {
				return rewrites(maps(), from, line)
			}) {
				continue
			}
			c.fail("%s: the base %s holds no line %s, and the list only shrinks: %s may let no import stand that the base's list does not", crossingListFile, base, line, line.Rule)
		}
	}
}

// rewrites says whether maps rewrite the crossing line from to the line to: the two have the same
// rule and remover, and to's importer and imported package are each from's or where one of maps
// moves it.
func rewrites(maps []moveMap, from, to baselineLine) bool {
	if from.Rule != to.Rule || from.Key != to.Key {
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

// moveKind is a move map's kind (tools/moves/README.md, "The map").
type moveKind string

const (
	fileRename    moveKind = "file_rename"
	fileSplit     moveKind = "file_split"
	goDeclExtract moveKind = "go_decl_extract"
)

// moveMap is what shrinkOnly and write --carry read of a move map (tools/moves/README.md), as
// readMoveMap reads it: its kind, the sources and destinations that it pairs by index, and the
// other files whose text it rewrites.
type moveMap struct {
	Kind         moveKind `json:"kind"`
	Sources      []string `json:"sources"`
	Destinations []string `json:"destinations"`
	NonGoTargets []string `json:"non_go_targets"`
}

// names says whether the map names list, a file under packages/envoy, among its non_go_targets by
// the file's own path: a directory or a glob there names no list here.
func (mm moveMap) names(list string) bool {
	return slices.Contains(mm.NonGoTargets, tables.EnvoyTree+"/"+list)
}

// movesFile says whether the map moves what the Go file from holds to the file to, both repository
// paths: a file_rename pair from its source, the file or a directory above it, to the same path
// under its destination; a go_decl_extract's declarations from a non-test file of its source
// package to its first destination, or a test file that one of its further pairs moves whole; or a
// file_split's one source file to an entry file under one of its destination directories.
func (mm moveMap) movesFile(from, to string) bool {
	switch mm.Kind {
	case fileRename:
		return mm.renames(from, to)
	case goDeclExtract:
		if path.Dir(from) == mm.Sources[0] && tables.IsNonTestGo(path.Base(from)) && to == mm.Destinations[0] {
			return true
		}
		for i := 1; i < len(mm.Sources) && i < len(mm.Destinations); i++ {
			if from == mm.Sources[i] && to == mm.Destinations[i] {
				return true
			}
		}
	case fileSplit:
		return from == mm.Sources[0] && slices.ContainsFunc(mm.Destinations, func(dir string) bool {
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
	case fileRename:
		return mm.renames(from, to)
	case goDeclExtract:
		return from == mm.Sources[0] && to == path.Dir(mm.Destinations[0])
	}
	return false
}

// movesKit says whether the map moves the kit from, a package path under packages/envoy, to the
// path to: a file_rename pair moves its directory there.
func (mm moveMap) movesKit(from, to string) bool {
	return mm.Kind == fileRename && mm.renames(tables.EnvoyTree+"/"+from, tables.EnvoyTree+"/"+to)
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
		mm, err := readMoveMap(c.fsys, manifest)
		if err != nil {
			return nil, err
		}
		maps = append(maps, mm)
	}
	return maps, nil
}

// readMoveMap reads the move map of the file manifest in fsys. In the fields that moveMap's
// methods read, it refuses, naming the manifest and each problem, what the move tool refuses
// (tools/moves/internal/manifest's Parse, and its file_split transform for the one shared file): a
// kind of none of the three, an empty sources or destinations, a path that is not clean and
// repository-relative, a file_rename whose sources and destinations differ in number, and a
// file_split of other than one file. That package is internal to the tools module, which requires
// this one, so this module cannot import it.
func readMoveMap(fsys fs.FS, manifest string) (moveMap, error) {
	data, err := fs.ReadFile(fsys, manifest)
	if err != nil {
		return moveMap{}, err
	}
	var mm moveMap
	if err := json.Unmarshal(data, &mm); err != nil {
		return moveMap{}, fmt.Errorf("%s: %w", manifest, err)
	}
	var problems []string
	switch mm.Kind {
	case fileRename, fileSplit, goDeclExtract:
	default:
		problems = append(problems, fmt.Sprintf("kind %q is none of %s, %s and %s", mm.Kind, fileRename, fileSplit, goDeclExtract))
	}
	for _, field := range []struct {
		name  string
		paths []string
	}{{"sources", mm.Sources}, {"destinations", mm.Destinations}, {"non_go_targets", mm.NonGoTargets}} {
		if len(field.paths) == 0 && field.name != "non_go_targets" {
			problems = append(problems, field.name+" is empty")
		}
		for _, p := range field.paths {
			if p == "" || p == "." || path.IsAbs(p) || path.Clean(p) != p || p == ".." || strings.HasPrefix(p, "../") {
				problems = append(problems, fmt.Sprintf("%s: %q is not a clean repository-relative path", field.name, p))
			}
		}
	}
	switch {
	case mm.Kind == fileRename && len(mm.Sources) != len(mm.Destinations):
		problems = append(problems, fmt.Sprintf("a file_rename pairs sources with destinations, and it has %d sources and %d destinations", len(mm.Sources), len(mm.Destinations)))
	case mm.Kind == fileSplit && len(mm.Sources) != 1:
		problems = append(problems, fmt.Sprintf("a file_split splits one shared file, and its sources name %d", len(mm.Sources)))
	}
	if len(problems) > 0 {
		return moveMap{}, fmt.Errorf("%s: %s", manifest, strings.Join(problems, "; "))
	}
	return mm, nil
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
