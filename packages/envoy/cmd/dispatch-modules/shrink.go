package main

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

// movesRegistry holds the move maps, from the repository's root (tools/moves/README.md).
const movesRegistry = "tools/moves/registry"

// shrinkOnly is check --base's rule: the crossing list and the kit list only shrink against the
// base, the commit base names. A line of the crossing list passes where the base's list holds a line
// of the same importer, import and rule, whatever its remover, and a kit where the base's list names
// it. A line or kit the base lacks passes only where a move map that the head holds and the base
// does not renames it one for one: a base line equal to it but for its importer, whose path a file
// or directory source of the map moves to the head line's importer, or a base kit that the map moves
// to the head's name. Where the base holds no such list, the list is new and refuses nothing. It
// reads the base and the base's registry with git, and the head's maps from the checkout.
func (c *checker) shrinkOnly(set *tables.Set, m *model, base string) {
	if _, err := c.git("rev-parse", "--verify", "--quiet", "--end-of-options", base+"^{commit}"); err != nil {
		c.fail("--base %s names no commit of the checkout: %v", base, err)
		return
	}
	var pairs [][2]string
	read := false
	renamed := func(from, to string) bool {
		if !read {
			read = true
			var err error
			if pairs, err = c.addedRenames(base); err != nil {
				c.fail("read the move maps that the head adds to the base %s: %v", base, err)
			}
		}
		return slices.ContainsFunc(pairs, func(p [2]string) bool {
			rest, ok := strings.CutPrefix(from, p[0])
			return ok && (rest == "" || strings.HasPrefix(rest, "/")) && to == p[1]+rest
		})
	}

	if data, ok := c.baseFile(base, kitsFile); ok {
		baseKits, err := parseKits(kitsFile+" at "+base, data)
		if err != nil {
			c.fail("%v", err)
		}
		for _, kit := range m.Kits {
			if slices.Contains(baseKits, kit) || slices.ContainsFunc(baseKits, func(from string) bool {
				return renamed(tables.EnvoyTree+"/"+from, tables.EnvoyTree+"/"+kit)
			}) {
				continue
			}
			c.fail("%s: the base %s does not name the kit %s, and the list only shrinks: %s allows Dispatch no kit that the base does not name", kitsFile, base, kit, reachesRule)
		}
	}

	if data, ok := c.baseFile(base, crossingListFile); ok {
		baseLines, err := parseList(crossingListFile+" at "+base, data, moduleIDs(set), true)
		if err != nil {
			c.fail("%v", err)
		}
		held := map[refusedPair]bool{}
		for _, line := range baseLines {
			held[refusedPair{line.Importer, line.Imported, line.Rule}] = true
		}
		for _, line := range m.Crossing {
			if held[refusedPair{line.Importer, line.Imported, line.Rule}] || slices.ContainsFunc(baseLines, func(from baselineLine) bool {
				return from.Imported == line.Imported && from.Rule == line.Rule && renamed(tables.EnvoyTree+"/"+from.Importer, tables.EnvoyTree+"/"+line.Importer)
			}) {
				continue
			}
			c.fail("%s: the base %s holds no line %s, and the list only shrinks: %s may let no import stand that the base's list does not", crossingListFile, base, line, line.Rule)
		}
	}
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

// moveMap is what shrinkOnly reads of a move map: its kind and the sources and destinations that it
// pairs by index.
type moveMap struct {
	Kind         string   `json:"kind"`
	Sources      []string `json:"sources"`
	Destinations []string `json:"destinations"`
}

// addedRenames gives each one-for-one move, a source path and its destination, of each move map
// that the head's registry holds and the base's does not: every pair of a file_rename, and the test
// files that a go_decl_extract moves whole, its pairs past the first.
func (c *checker) addedRenames(base string) ([][2]string, error) {
	manifests, err := fs.Glob(c.fsys, movesRegistry+"/*/manifest.json")
	if err != nil {
		return nil, err
	}
	listed, err := c.git("ls-tree", "-r", "--name-only", "--end-of-options", base, "--", movesRegistry)
	if err != nil {
		return nil, err
	}
	atBase := strings.Fields(string(listed))
	var pairs [][2]string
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
		first := 0
		switch mm.Kind {
		case "file_rename":
		case "go_decl_extract":
			first = 1
		default:
			continue
		}
		for i := first; i < len(mm.Sources) && i < len(mm.Destinations); i++ {
			pairs = append(pairs, [2]string{mm.Sources[i], mm.Destinations[i]})
		}
	}
	return pairs, nil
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
